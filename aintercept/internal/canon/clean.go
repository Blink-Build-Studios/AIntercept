package canon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// No NUL and no oversized value reach Postgres (docs/PIPELINE.md §3.1): its
// text can't hold NUL, and a btree entry over 2,704 bytes fails the insert,
// so either would wedge a key and roll back the raw file it came in. Records
// are built with these (records.Clean), and cleaned again as a worker reads
// them, so the state, the oracle and the API all see the same values. Only
// pathological input changes.
//
// The caps leave room for the widest key a value reaches: step_keys' run
// index holds a prompt id, a session id, a call id and a command (4 × 512
// bytes and its fixed columns: about 2.1 KB), and session_minute_keys' MCP
// tool key is a server and a tool as JSON text (each ≤ MaxToolNameBytes, up
// to 6× as \u escapes) beside a session id (about 2.1 KB).

// MaxIDBytes is the longest client-controlled id kept as it is; a longer one
// becomes sha256:<hex> of it.
const MaxIDBytes = 512

// MaxTextBytes is the longest other text a record keeps (a header value, a
// claim, a path, a command, a file): a longer one is cut there, at a
// character's start. Text is cut rather than hashed so what's left reads;
// the raw file keeps the whole value.
const MaxTextBytes = 512

// MaxLongTextBytes is the cap on the few texts no index or rollup key ever
// holds and that run long in real traffic: a call's path (a page token in its
// query), its error and an Interceptor verdict's reason (records.Clean's
// longText). pg's TestLongTextIsNeverIndexed keeps them out of every index.
const MaxLongTextBytes = 4 << 10

// A request's tool list (Request.ToolsOffered) keeps at most MaxTools names
// of at most MaxToolNameBytes (the providers allow 64 to 128 characters) and
// at most MaxToolListBytes in all: the first names, in order. The tools a call
// used (ToolUsesJSON) are held to the same caps.
const (
	MaxToolNameBytes = 128
	MaxTools         = 1000
	MaxToolListBytes = 64 << 10
)

// CleanText is s with each NUL replaced by U+FFFD.
func CleanText(s string) string {
	if strings.IndexByte(s, 0) < 0 {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "\uFFFD")
}

// CleanJSON is CleanText for a JSON document, which also replaces each \u0000
// escape with \ufffd: a reader that decodes it gets no NUL either. Other
// escapes, and the document's key order, are kept.
func CleanJSON(s string) string {
	s = CleanText(s)
	if !strings.Contains(s, `\u0000`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		if strings.HasPrefix(s[i:], `\u0000`) {
			b.WriteString(`\ufffd`)
			i += 5
			continue
		}
		b.WriteString(s[i : i+2]) // an escape: its character isn't the start of another
		i++
	}
	return b.String()
}

// CleanID is CleanText for a client-controlled id (a session, request, call,
// event or prompt id); one over MaxIDBytes then becomes sha256:<hex> of it.
func CleanID(s string) string {
	s = CleanText(s)
	if len(s) <= MaxIDBytes {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CapText is CleanText for client text, cut to MaxTextBytes.
func CapText(s string) string { return truncate(CleanText(s), MaxTextBytes) }

// CapLongText is CleanText for long client text, cut to MaxLongTextBytes.
func CapLongText(s string) string { return truncate(CleanText(s), MaxLongTextBytes) }

// truncate is s cut to at most n bytes, at a character's start.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// jsonStrings is how many strings (keys included) JSON document s holds and
// the longest one's length as written (escapes included: a decoded string is
// never longer). It allocates nothing, so a document within the caps costs a
// scan.
func jsonStrings(s string) (n, longest int) {
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		j := i + 1
		for j < len(s) && s[j] != '"' {
			if s[j] == '\\' {
				j++
			}
			j++
		}
		n++
		longest = max(longest, j-i-1)
		i = j
	}
	return n, longest
}

// CleanToolList is a request's tool list (a JSON array of names, sorted and
// distinct) held to the caps: each name cut to MaxToolNameBytes, then the
// first names up to MaxTools and MaxToolListBytes. Not an array of strings:
// none (""). Idempotent; a list within the caps comes back as it is.
func CleanToolList(s string) string {
	if s == "" {
		return ""
	}
	if n, longest := jsonStrings(s); len(s) <= MaxToolListBytes && n <= MaxTools && longest <= MaxToolNameBytes && s[0] == '[' {
		return s
	}
	var names []string
	if json.Unmarshal([]byte(s), &names) != nil {
		return ""
	}
	for i, n := range names {
		names[i] = truncate(CleanText(n), MaxToolNameBytes)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	size := 2 // []
	for i, n := range names {
		b, _ := json.Marshal(n)
		if size += len(b) + 1; i == MaxTools || size > MaxToolListBytes {
			names = names[:i]
			break
		}
	}
	if len(names) == 0 {
		return ""
	}
	return Marshal(names)
}

// CleanToolUses is the tools a call used (a JSON array of
// events.ToolCallCount) held to the tool list's caps: each name, server and
// tool cut to MaxToolNameBytes, and the first up to MaxTools and
// MaxToolListBytes. Anything else comes back as it is.
func CleanToolUses(s string) string {
	if _, longest := jsonStrings(s); len(s) <= MaxToolListBytes && longest <= MaxToolNameBytes {
		return s
	}
	var uses []events.ToolCallCount
	if json.Unmarshal([]byte(s), &uses) != nil {
		return s
	}
	size := 2
	for i := range uses {
		u := &uses[i]
		u.Name, u.Server = truncate(CleanText(u.Name), MaxToolNameBytes), truncate(CleanText(u.Server), MaxToolNameBytes)
		u.Tool, u.Kind = truncate(CleanText(u.Tool), MaxToolNameBytes), truncate(CleanText(u.Kind), MaxToolNameBytes)
		b, _ := json.Marshal(u)
		if size += len(b) + 1; i == MaxTools || size > MaxToolListBytes {
			uses = uses[:i]
			break
		}
	}
	return Marshal(uses)
}

// CleanDetail is what a call did (events.CallDetail as JSON) with each value
// a rollup keys by held to the caps: a tool's name to MaxToolNameBytes; its
// commands, file, subagent type and patches' files to MaxTextBytes; and each
// tool call's id, and the ids its results are kept by, as CleanID (so a
// result still finds its call). Its text is kept as the observer cut it.
// Anything else comes back as it is.
func CleanDetail(s string) string {
	if _, longest := jsonStrings(s); longest <= MaxToolNameBytes {
		return s
	}
	var d events.CallDetail
	if !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &d) != nil {
		return s
	}
	changed := false
	set := func(p *string, v string) {
		if v != *p {
			*p, changed = v, true
		}
	}
	for i := range d.Calls {
		c := &d.Calls[i]
		set(&c.ID, CleanID(c.ID))
		set(&c.Tool, truncate(CleanText(c.Tool), MaxToolNameBytes))
		set(&c.File, CapText(c.File))
		set(&c.Subagent, CapText(c.Subagent))
		for j := range c.Commands {
			set(&c.Commands[j], CapText(c.Commands[j]))
		}
		for j := range c.Patches {
			set(&c.Patches[j].File, CapText(c.Patches[j].File))
		}
	}
	if len(d.Results) > 0 {
		ids := make([]string, 0, len(d.Results))
		for id := range d.Results {
			ids = append(ids, id)
		}
		slices.Sort(ids) // two ids that clean the same: the first's result, whatever the order
		out := make(map[string]events.ToolResult, len(ids))
		for _, id := range ids {
			c := CleanID(id)
			if _, dup := out[c]; c != id {
				changed = true
				if dup {
					continue
				}
			}
			out[c] = d.Results[id]
		}
		d.Results = out
	}
	if !changed {
		return s
	}
	return Marshal(d)
}
