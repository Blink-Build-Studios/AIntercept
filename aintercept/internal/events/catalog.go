package events

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ── Endpoint catalog ─────────────────────────────────────────────────────────
//
// endpoints.json names every provider endpoint we know, its channel (what it
// carries: model calls, remote-session events, metrics, config, …) and its
// status:
//
//   - parsed: an extractor reads it. Sampling asks whether the extractor got
//     everything (recognitionGap), as before.
//   - backlog: known, worth parsing, not parsed yet. The note says what it
//     carries. Sampled once per new shape per replica, so its structure stays
//     visible without spending the budget on repeats.
//   - ignored: reviewed and judged to carry nothing. Silent only at the shapes
//     listed (the key structures that were reviewed); any other shape is
//     sampled as ignored_shape_changed.
//   - counted: seen, never read or stored. The observer doesn't buffer or
//     parse its bodies and takes no samples; the pipeline writes no calls row,
//     only a count per credential per day (counted_calls). For high-volume
//     endpoints that carry nothing about the person; reason says why.
//
// Anything the catalog doesn't name is unrecognized and sampled as before.
// Nothing is presumed known: an endpoint is quiet only at a reviewed shape.
//
// Matching is exact on host (or "*") and method (none listed: any), and
// segment by segment on the path: "*" is one segment, a final "**" the rest
// (zero or more). Query and fragment are ignored. The first entry that matches
// wins, so specific entries come before general ones.

//go:embed endpoints.json
var endpointsJSON []byte

// Catalog statuses.
const (
	StatusParsed  = "parsed"
	StatusBacklog = "backlog"
	StatusIgnored = "ignored"
	StatusCounted = "counted"
)

// Sample statuses: which of the report's lists a schema sample belongs to.
const (
	SampleUnrecognized        = "unrecognized"          // no catalog entry, or a parsed one with a gap
	SampleBacklog             = "backlog"               // a backlog endpoint's shape
	SampleIgnoredShapeChanged = "ignored_shape_changed" // an ignored endpoint at a shape nobody reviewed
	SampleClientEvent         = "client_event"          // a client event the registry lacks
)

// ChannelUnknown is the channel of a request the catalog doesn't name.
const ChannelUnknown = "unknown"

// ChannelModel is the model calls' and chat turns' channel (canon.IsInference).
const ChannelModel = "model"

// Endpoint is one catalog entry.
type Endpoint struct {
	ID      string   `json:"id"`
	Hosts   []string `json:"hosts"`
	Methods []string `json:"methods,omitempty"`
	Path    string   `json:"path"`
	Channel string   `json:"channel"`
	Status  string   `json:"status"`
	Note    string   `json:"note,omitempty"`   // backlog: what it carries
	Reason  string   `json:"reason,omitempty"` // ignored, counted: why
	Shapes  []string `json:"shapes,omitempty"` // ignored: the reviewed shapes (ShapeOf)

	segs   []string
	shapes map[string]bool
}

type catalogFile struct {
	Channels  map[string]string `json:"channels"`
	Endpoints []*Endpoint       `json:"endpoints"`
}

var catalog = mustLoadCatalog(endpointsJSON)

func mustLoadCatalog(b []byte) *catalogFile {
	c, err := loadCatalog(b)
	if err != nil {
		panic("events: endpoints.json: " + err.Error())
	}
	return c
}

func loadCatalog(b []byte) (*catalogFile, error) {
	var c catalogFile
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	for _, e := range c.Endpoints {
		e.segs = strings.Split(strings.Trim(e.Path, "/"), "/")
		e.shapes = map[string]bool{}
		for _, s := range e.Shapes {
			e.shapes[s] = true
		}
	}
	return &c, nil
}

// Channels returns the catalog's channels and what each carries, plus
// ChannelUnknown.
func Channels() map[string]string {
	out := map[string]string{ChannelUnknown: "not in the endpoint catalog"}
	for k, v := range catalog.Channels {
		out[k] = v
	}
	return out
}

// LookupEndpoint returns the first catalog entry matching the request, or nil.
func LookupEndpoint(host, method, path string) *Endpoint {
	return catalog.lookup(host, method, path)
}

func (c *catalogFile) lookup(host, method, path string) *Endpoint {
	host = strings.ToLower(host)
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for _, e := range c.Endpoints {
		if (contains(e.Hosts, host) || contains(e.Hosts, "*")) &&
			(len(e.Methods) == 0 || contains(e.Methods, strings.ToUpper(method))) &&
			matchSegs(e.segs, segs) {
			return e
		}
	}
	return nil
}

// RequestChannel is a request's channel: its catalog entry's, else
// ChannelUnknown. The pipeline stores it as calls.kind.
func RequestChannel(host, method, path string) string {
	if e := LookupEndpoint(host, method, path); e != nil {
		return e.Channel
	}
	return ChannelUnknown
}

// matchSegs matches a path's segments against a pattern's.
func matchSegs(pattern, path []string) bool {
	for i, p := range pattern {
		if p == "**" && i == len(pattern)-1 {
			return true
		}
		if i >= len(path) || (p != "*" && p != path[i]) || (p == "*" && path[i] == "") {
			return false
		}
	}
	return len(path) == len(pattern)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ── Shapes ────────────────────────────────────────────────────────────────

// arrayKey is how a skeleton writes an array: {"array[n]": [element shapes]}.
var arrayKey = regexp.MustCompile(`^array\[\d+\]$`)

// ShapeOf is a fingerprint's shape: a short hash of its request's and
// response's body kinds (and framing) and leaf key paths (a.b[].c, as the
// client-event registry writes them; a protobuf field's numbers in place of
// keys). A stream's event and message types are paths too
// (events[content_block_delta].delta.text), so a new type is a new shape.
// Values never enter it, so two bodies with the same keys share a shape.
// "" when the fingerprint has no body at all.
func ShapeOf(fp *SchemaFingerprint) string {
	if fp == nil || (fp.Request == nil && fp.Response == nil) {
		return ""
	}
	var lines []string
	for _, half := range []struct {
		name string
		b    *BodyShape
	}{{"req", fp.Request}, {"resp", fp.Response}} {
		if half.b == nil {
			lines = append(lines, half.name+" none")
			continue
		}
		kind := half.name + " kind=" + half.b.Kind
		if half.b.Framing != "" {
			kind += " framing=" + half.b.Framing
		}
		lines = append(lines, kind)
		seen := map[string]bool{}
		var v any
		if len(half.b.Skeleton) > 0 && json.Unmarshal(half.b.Skeleton, &v) == nil {
			skeletonPaths(v, "", seen)
		}
		for _, stream := range []struct {
			name string
			m    map[string][]json.RawMessage
		}{{"events", half.b.Events}, {"messages", half.b.Messages}} {
			for typ, vs := range stream.m {
				p := stream.name + "[" + typ + "]"
				seen[p] = true
				for _, sk := range vs {
					var v any
					if json.Unmarshal(sk, &v) == nil {
						skeletonPaths(v, p, seen)
					}
				}
			}
		}
		for p := range seen {
			lines = append(lines, half.name+" "+p)
		}
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}

// skeletonPaths collects a skeleton's leaf key paths. A JSON array
// ({"array[n]": [...]}) and a repeated protobuf field ({"repeated": [...]})
// are p[].
func skeletonPaths(v any, p string, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 1 {
			for k, c := range x {
				if els, ok := c.([]any); ok && (arrayKey.MatchString(k) || k == "repeated") {
					if len(els) == 0 {
						out[p+"[]"] = true
					}
					for _, el := range els {
						skeletonPaths(el, p+"[]", out)
					}
					return
				}
			}
		}
		if len(x) == 0 {
			out[p+"{}"] = true
		}
		for k, c := range x {
			if p == "" {
				skeletonPaths(c, k, out)
			} else {
				skeletonPaths(c, p+"."+k, out)
			}
		}
	default:
		out[p] = true
	}
}

// Counted reports whether the request's endpoint is only counted (StatusCounted):
// no body buffered or parsed, no sample, no calls row.
func Counted(host, method, path string) bool {
	e := LookupEndpoint(host, method, path)
	return e != nil && e.Status == StatusCounted
}

// ClassifySample places a schema sample on the report's lists: its status
// (Sample*), and its catalog entry when it has one. keep is false for an
// ignored endpoint at a reviewed shape, which isn't reported.
func ClassifySample(host, method, path string, fp *SchemaFingerprint) (status string, e *Endpoint, keep bool) {
	if fp != nil && strings.HasPrefix(fp.Reason, "new_client_event") {
		return SampleClientEvent, nil, true
	}
	e = LookupEndpoint(host, method, path)
	if e == nil {
		return SampleUnrecognized, nil, true
	}
	switch e.Status {
	case StatusBacklog:
		return SampleBacklog, e, true
	case StatusIgnored:
		if e.shapes[ShapeOf(fp)] {
			return "", e, false
		}
		return SampleIgnoredShapeChanged, e, true
	case StatusCounted:
		return "", e, false // never sampled (samples taken before it was counted)
	}
	return SampleUnrecognized, e, true
}

// validate checks a catalog's entries (tests and loadCatalog's callers).
func (c *catalogFile) validate() []string {
	var errs []string
	ids := map[string]bool{}
	for i, e := range c.Endpoints {
		where := fmt.Sprintf("entry %d (%s)", i, e.ID)
		if e.ID == "" || ids[e.ID] {
			errs = append(errs, where+": missing or duplicate id")
		}
		ids[e.ID] = true
		if len(e.Hosts) == 0 || !strings.HasPrefix(e.Path, "/") {
			errs = append(errs, where+": needs hosts and a rooted path")
		}
		for _, h := range e.Hosts {
			if h != strings.ToLower(h) {
				errs = append(errs, where+": host "+h+" must be lowercase")
			}
		}
		for _, m := range e.Methods {
			if m != strings.ToUpper(m) {
				errs = append(errs, where+": method "+m+" must be uppercase")
			}
		}
		for j, s := range e.segs {
			if s == "**" && j != len(e.segs)-1 {
				errs = append(errs, where+": ** must be the last segment")
			}
		}
		if _, ok := c.Channels[e.Channel]; !ok {
			errs = append(errs, where+": channel "+e.Channel+" is not in channels")
		}
		switch e.Status {
		case StatusParsed:
		case StatusBacklog:
			if e.Note == "" {
				errs = append(errs, where+": a backlog entry says what it carries (note)")
			}
		case StatusIgnored:
			if e.Reason == "" {
				errs = append(errs, where+": an ignored entry says why (reason)")
			}
		case StatusCounted:
			if e.Reason == "" {
				errs = append(errs, where+": a counted entry says why (reason)")
			}
		default:
			errs = append(errs, where+": status must be parsed, backlog, ignored or counted")
		}
	}
	return errs
}
