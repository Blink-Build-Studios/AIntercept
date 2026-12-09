package events

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// Limits caps what the observer records of a value a client or provider
// sends, so one request can't make a row (and what the observer and the
// workers hold for it) arbitrarily large: tool names and tool lists, header
// values, and every other text field. A value over its cap is cut to its
// first bytes (on a UTF-8 boundary); a list over its caps keeps its first
// entries. The cut is deterministic, so the same request records the same
// row, and counted (the processor's Stats.Capped). Bodies recorded in full
// interception (BodyB64) are never cut: they're bounded by Envoy's chunks.
//
// The load into Postgres caps again, tighter where an index needs it
// (records.Clean): these caps bound memory and raw files, not columns.
type Limits struct {
	// ToolNameBytes caps each tool name (and its server and bare name).
	ToolNameBytes int
	// Tools caps the entries of one tool list (tools declared, tools called,
	// tools an MCP server listed).
	Tools int
	// ToolListBytes caps the names of one tool list, together.
	ToolListBytes int
	// HeaderValueBytes caps each header value (and name) recorded: a header
	// row's headers, a call's client and provider headers.
	HeaderValueBytes int
	// TextBytes caps every other text field.
	TextBytes int
}

// DefaultLimits are the observer's caps unless configured otherwise. Each is
// far above what the clients send: Anthropic and OpenAI tool names are at
// most 128 characters, a busy Claude Code session declares a few hundred
// tools of a few dozen bytes each, and Envoy itself caps a request's headers
// at 60 KiB.
var DefaultLimits = Limits{
	ToolNameBytes:    256,
	Tools:            1024,
	ToolListBytes:    64 << 10,
	HeaderValueBytes: 8 << 10,
	TextBytes:        4 << 10,
}

// withDefaults fills unset (zero or negative) caps from DefaultLimits.
func (l Limits) withDefaults() Limits {
	pick := func(v, d int) int {
		if v > 0 {
			return v
		}
		return d
	}
	return Limits{
		ToolNameBytes:    pick(l.ToolNameBytes, DefaultLimits.ToolNameBytes),
		Tools:            pick(l.Tools, DefaultLimits.Tools),
		ToolListBytes:    pick(l.ToolListBytes, DefaultLimits.ToolListBytes),
		HeaderValueBytes: pick(l.HeaderValueBytes, DefaultLimits.HeaderValueBytes),
		TextBytes:        pick(l.TextBytes, DefaultLimits.TextBytes),
	}
}

// Apply caps e's fields in place and reports whether it cut anything. Maps,
// slices and structs e shares by reference (its headers with the stream that
// made it, say) are never written: a capped one is replaced by a copy.
func (l Limits) Apply(e *Event) bool {
	v := reflect.ValueOf(e).Elem()
	nv, changed := l.capStruct(v)
	if changed {
		v.Set(nv)
	}
	return changed
}

// cutText is s cut to at most n bytes, on a rune boundary, in a string of
// its own (a cut that kept the original's backing array would hold all of it).
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return strings.Clone(s[:i])
}

// How a field is capped.
type capKind int

const (
	capString      capKind = iota // TextBytes
	capStrings                    // each element: TextBytes
	capToolNames                  // a list of tool names (MCPCall.ToolsListed)
	capHeaders                    // map[string]string: HeaderValueBytes
	capToolRefs                   // []ToolRef
	capToolCounts                 // []ToolCallCount
	capStructField                // a struct: its fields in turn
	capStructPtr                  // a pointer to one
	capStructs                    // a slice of them
)

type capPlan struct {
	index int
	kind  capKind
}

// uncapped are the fields never cut: bodies recorded in full interception
// (bounded by Envoy's chunks), the dev preview (its own cap), and the
// structure-only schema fingerprint.
var uncapped = map[string]bool{"BodyB64": true, "BodyPreview": true, "SchemaFingerprint": true}

var (
	capPlans      sync.Map // reflect.Type -> []capPlan
	toolRefType   = reflect.TypeOf([]ToolRef(nil))
	toolCountType = reflect.TypeOf([]ToolCallCount(nil))
	stringsType   = reflect.TypeOf([]string(nil))
	headersType   = reflect.TypeOf(map[string]string(nil))
)

func capPlanOf(t reflect.Type) []capPlan {
	if p, ok := capPlans.Load(t); ok {
		return p.([]capPlan)
	}
	var out []capPlan
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() || uncapped[f.Name] {
			continue
		}
		ft := f.Type
		kind := capKind(-1)
		switch {
		case ft == toolRefType:
			kind = capToolRefs
		case ft == toolCountType:
			kind = capToolCounts
		case ft.Kind() == reflect.String:
			kind = capString
		case ft == stringsType && f.Name == "ToolsListed":
			kind = capToolNames
		case ft == stringsType:
			kind = capStrings
		case ft == headersType:
			kind = capHeaders
		case ft.Kind() == reflect.Struct:
			kind = capStructField
		case ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct:
			kind = capStructPtr
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			kind = capStructs
		}
		// Anything else (numbers, free-form JSON a client sends as metadata,
		// counts by name) is left as it is.
		if kind >= 0 {
			out = append(out, capPlan{index: i, kind: kind})
		}
	}
	capPlans.Store(t, out)
	return out
}

// capStruct is v with its fields capped, and whether any was: v itself when
// none was, else a copy.
func (l Limits) capStruct(v reflect.Value) (reflect.Value, bool) {
	var out reflect.Value // the copy, made at the first cut
	for _, p := range capPlanOf(v.Type()) {
		nv, changed := l.capField(v.Field(p.index), p.kind)
		if !changed {
			continue
		}
		if !out.IsValid() {
			out = reflect.New(v.Type()).Elem()
			out.Set(v)
		}
		out.Field(p.index).Set(nv)
	}
	if !out.IsValid() {
		return v, false
	}
	return out, true
}

func (l Limits) capField(f reflect.Value, kind capKind) (reflect.Value, bool) {
	switch kind {
	case capString:
		if s := f.String(); len(s) > l.TextBytes {
			return reflect.ValueOf(cutText(s, l.TextBytes)).Convert(f.Type()), true
		}
	case capStrings:
		if s, ok := l.capEach(f.Interface().([]string)); ok {
			return reflect.ValueOf(s), true
		}
	case capToolNames:
		if s, ok := l.capToolNameList(f.Interface().([]string)); ok {
			return reflect.ValueOf(s), true
		}
	case capHeaders:
		if f.IsNil() {
			return f, false
		}
		if m, ok := l.capHeaderMap(f); ok {
			return m, true
		}
	case capToolRefs:
		if t, ok := l.capToolRefList(f.Interface().([]ToolRef)); ok {
			return reflect.ValueOf(t), true
		}
	case capToolCounts:
		if t, ok := l.capToolCountList(f.Interface().([]ToolCallCount)); ok {
			return reflect.ValueOf(t), true
		}
	case capStructField:
		return l.capStruct(f)
	case capStructPtr:
		if f.IsNil() {
			return f, false
		}
		if nv, ok := l.capStruct(f.Elem()); ok {
			p := reflect.New(f.Type().Elem())
			p.Elem().Set(nv)
			return p, true
		}
	case capStructs:
		var out reflect.Value
		for i := 0; i < f.Len(); i++ {
			nv, ok := l.capStruct(f.Index(i))
			if !ok {
				continue
			}
			if !out.IsValid() {
				out = reflect.MakeSlice(f.Type(), f.Len(), f.Len())
				reflect.Copy(out, f)
			}
			out.Index(i).Set(nv)
		}
		if out.IsValid() {
			return out, true
		}
	}
	return f, false
}

// capEach cuts each string of s to TextBytes; a copy when any was cut.
func (l Limits) capEach(s []string) ([]string, bool) {
	var out []string
	for i, v := range s {
		if len(v) <= l.TextBytes {
			continue
		}
		if out == nil {
			out = append([]string(nil), s...)
		}
		out[i] = cutText(v, l.TextBytes)
	}
	return out, out != nil
}

// capHeaderMap cuts a header map's names and values to HeaderValueBytes; a
// copy when any was cut (two names the same after the cut keep the first in
// order, so the result doesn't depend on map order).
func (l Limits) capHeaderMap(f reflect.Value) (reflect.Value, bool) {
	m := f.Interface().(map[string]string)
	over := false
	for k, v := range m {
		if len(k) > l.HeaderValueBytes || len(v) > l.HeaderValueBytes {
			over = true
			break
		}
	}
	if !over {
		return f, false
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make(map[string]string, len(m))
	for _, k := range keys {
		ck := cutText(k, l.HeaderValueBytes)
		if _, dup := out[ck]; !dup {
			out[ck] = cutText(m[k], l.HeaderValueBytes)
		}
	}
	return reflect.ValueOf(out), true
}

// toolsKept is how many of a tool list's n entries fit the count and total
// size caps, each name taking at most ToolNameBytes; nameLen is the i'th
// name's length.
func (l Limits) toolsKept(n int, nameLen func(int) int) int {
	total := 0
	for i := 0; i < n; i++ {
		total += min(nameLen(i), l.ToolNameBytes)
		if i >= l.Tools || total > l.ToolListBytes {
			return i
		}
	}
	return n
}

// capToolNameList caps a list of tool names: each name, then the list's
// length and total size. Names the same after the cut keep the first.
func (l Limits) capToolNameList(s []string) ([]string, bool) {
	keep := l.toolsKept(len(s), func(i int) int { return len(s[i]) })
	over := keep < len(s)
	for _, v := range s[:keep] {
		over = over || len(v) > l.ToolNameBytes
	}
	if !over {
		return s, false
	}
	out := make([]string, 0, keep)
	seen := map[string]bool{}
	for _, v := range s[:keep] {
		v = cutText(v, l.ToolNameBytes)
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out, true
}

// capToolRefList caps a declared tool list (as capToolNameList).
func (l Limits) capToolRefList(s []ToolRef) ([]ToolRef, bool) {
	keep := l.toolsKept(len(s), func(i int) int { return len(s[i].Name) })
	over := keep < len(s)
	for _, t := range s[:keep] {
		over = over || len(t.Name) > l.ToolNameBytes || len(t.Server) > l.ToolNameBytes || len(t.Tool) > l.ToolNameBytes
	}
	if !over {
		return s, false
	}
	out := make([]ToolRef, 0, keep)
	seen := map[string]bool{}
	for _, t := range s[:keep] {
		t.Name, t.Server, t.Tool = cutText(t.Name, l.ToolNameBytes), cutText(t.Server, l.ToolNameBytes), cutText(t.Tool, l.ToolNameBytes)
		if !seen[t.Name] {
			seen[t.Name] = true
			out = append(out, t)
		}
	}
	return out, true
}

// capToolCountList caps a tool-count list (as capToolNameList); counts of
// names the same after the cut are added together, so each name is one
// entry, as before.
func (l Limits) capToolCountList(s []ToolCallCount) ([]ToolCallCount, bool) {
	keep := l.toolsKept(len(s), func(i int) int { return len(s[i].Name) })
	over := keep < len(s)
	for _, t := range s[:keep] {
		over = over || len(t.Name) > l.ToolNameBytes || len(t.Server) > l.ToolNameBytes || len(t.Tool) > l.ToolNameBytes
	}
	if !over {
		return s, false
	}
	out := make([]ToolCallCount, 0, keep)
	at := map[string]int{}
	for _, t := range s[:keep] {
		t.Name, t.Server, t.Tool = cutText(t.Name, l.ToolNameBytes), cutText(t.Server, l.ToolNameBytes), cutText(t.Tool, l.ToolNameBytes)
		key := t.Name + "\x00" + t.Server
		if i, ok := at[key]; ok {
			out[i].Count += t.Count
			continue
		}
		at[key] = len(out)
		out = append(out, t)
	}
	return out, true
}
