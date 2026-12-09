package canon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// Postgres text can't hold NUL, and a btree entry over about 2.7 KB fails its
// insert (docs/PIPELINE.md §3.1): what canon does to a value so neither reaches it.

func TestCleanText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"plain", "plain"},
		{"a\x00b", "a\uFFFDb"},
		{"\x00\x00", "\uFFFD\uFFFD"},
		{"é\x00日本", "é\uFFFD日本"},
		{`a\u0000b`, `a\u0000b`}, // text, not JSON: its characters are kept
	}
	for _, c := range cases {
		if got := CleanText(c.in); got != c.want {
			t.Errorf("CleanText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanJSON(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"a":"b"}`, `{"a":"b"}`},
		{`{"a":"x\u0000y"}`, `{"a":"x\ufffdy"}`},
		{`{"a\u0000":"\u0000"}`, `{"a\ufffd":"\ufffd"}`},
		{`{"a":"x\\u0000y"}`, `{"a":"x\\u0000y"}`},       // an escaped backslash, then text
		{`{"a":"x\\\u0000y"}`, `{"a":"x\\\ufffdy"}`},     // an escaped backslash, then a NUL
		{`{"a":"\u00001"}`, `{"a":"\ufffd1"}`},           // only the four digits
		{`{"a":"\u0001"}`, `{"a":"\u0001"}`},             // other escapes stay
		{"{\"a\":\"raw\x00\"}", "{\"a\":\"raw\uFFFD\"}"}, // a raw NUL too
		{`{"a":"ends\`, `{"a":"ends\`},                   // truncated: kept as it is
	}
	for _, c := range cases {
		if got := CleanJSON(c.in); got != c.want {
			t.Errorf("CleanJSON(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// What a decoder then reads holds no NUL, and the key order is the client's.
	var v map[string]string
	if err := json.Unmarshal([]byte(CleanJSON(`{"z":"a\u0000","a":"b"}`)), &v); err != nil || strings.ContainsRune(v["z"], 0) {
		t.Fatalf("decoded %q, %v", v, err)
	}
}

func TestCleanID(t *testing.T) {
	at := strings.Repeat("x", MaxIDBytes)
	over := at + "y"
	sum := sha256.Sum256([]byte(over))
	hashed := "sha256:" + hex.EncodeToString(sum[:])
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"short", "s1", "s1"},
		{"exactly the cap", at, at},
		{"one over", over, hashed},
		{"5 KB", strings.Repeat("é", 2560), ""},
		{"NUL", "s\x001", "s\uFFFD1"},
	}
	for _, c := range cases {
		got := CleanID(c.in)
		if c.want == "" && c.in != "" {
			if !strings.HasPrefix(got, "sha256:") || len(got) != 7+64 {
				t.Errorf("%s: CleanID = %q, want sha256:<hex>", c.name, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s: CleanID(%q…) = %q, want %q", c.name, c.in[:min(len(c.in), 10)], got, c.want)
		}
	}
	// NUL is replaced before the length is measured, and the result is stable.
	nul := strings.Repeat("\x00", MaxIDBytes)
	if got := CleanID(nul); !strings.HasPrefix(got, "sha256:") {
		t.Errorf("512 NULs are 1,536 bytes as U+FFFD: want hashed, got %d bytes", len(got))
	}
	for _, in := range []string{"s1", over, nul, "a\x00b"} {
		once := CleanID(in)
		if twice := CleanID(once); twice != once {
			t.Errorf("CleanID isn't idempotent: %q then %q", once, twice)
		}
		if strings.ContainsRune(once, 0) || len(once) > MaxIDBytes {
			t.Errorf("CleanID(%q…) = %q", in[:min(len(in), 10)], once)
		}
	}
}

func TestCleanLeavesCleanValuesAlone(t *testing.T) {
	// The common case allocates nothing: the same string comes back.
	s := strings.Repeat("abc", 100)
	list := Marshal([]string{"Bash", "Edit", "Read", "mcp__github__create_issue"})
	uses := Marshal([]events.ToolCallCount{{Name: "Bash", Tool: "Bash", Kind: "builtin", Count: 2}})
	if n := testing.AllocsPerRun(100, func() {
		_, _, _, _ = CleanText(s), CleanID(s), CleanJSON(s), CapText(s)
		_, _ = CleanToolList(list), CleanToolUses(uses)
	}); n != 0 {
		t.Errorf("%v allocations for a clean value", n)
	}
}

// Client text is capped at MaxTextBytes, on a character boundary: every btree
// key it reaches, alone or beside an id (session_minute_keys: a session id and a
// key), stays under Postgres's 2,704-byte limit.
func TestCapText(t *testing.T) {
	at := strings.Repeat("x", MaxTextBytes)
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"short", "Mozilla/5.0", "Mozilla/5.0"},
		{"exactly the cap", at, at},
		{"one over", at + "y", at},
		{"NUL", "a\x00b", "a�b"},
		// é is two bytes: the cap falls inside the 256th, which goes whole.
		{"a character across the cap", "x" + strings.Repeat("é", 300), "x" + strings.Repeat("é", 255)},
		{"three-byte characters", "x" + strings.Repeat("日", 200), "x" + strings.Repeat("日", 170)},
	}
	for _, c := range cases {
		got := CapText(c.in)
		if got != c.want {
			t.Errorf("%s: CapText = %d bytes %q…, want %d bytes", c.name, len(got), got[:min(len(got), 12)], len(c.want))
		}
		if !utf8.ValidString(got) || len(got) > MaxTextBytes {
			t.Errorf("%s: %d bytes, valid %v", c.name, len(got), utf8.ValidString(got))
		}
		if again := CapText(got); again != got {
			t.Errorf("%s: CapText isn't idempotent", c.name)
		}
	}
	// A path (a page token in its query), an error and a verdict's reason keep
	// more: no index holds them (pg TestLongTextIsNeverIndexed).
	path := "/backend-api/ps/plugins/list?pageToken=" + strings.Repeat("t", 800)
	if CapLongText(path) != path || len(CapLongText(path+strings.Repeat("t", 5000))) != MaxLongTextBytes {
		t.Error("CapLongText: an 840-byte path is cut, or a 5 KB one isn't")
	}
	// Deterministic: the same long value gives the same text wherever it's capped,
	// so rows derived from it still join.
	long := strings.Repeat("acct-", 400)
	if CapText(long) != CapText(strings.Clone(long)) {
		t.Error("the same value capped twice differs")
	}
}

// A request's tool list (Request.ToolsOffered: names, sorted and distinct)
// keeps at most MaxTools names of at most MaxToolNameBytes, and at most
// MaxToolListBytes in all (docs/PIPELINE.md §3.1): a tool_lists row stays small.
func TestCleanToolList(t *testing.T) {
	ok := Marshal([]string{"Bash", "Read", "mcp__github__create_issue"})
	if got := CleanToolList(ok); got != ok {
		t.Errorf("a clean list changed: %s", got)
	}
	if got := CleanToolList(""); got != "" {
		t.Errorf("no list became %q", got)
	}
	if got := CleanToolList(`{"not":"a list"}`); got != "" {
		t.Errorf("something that isn't a list became %q", got)
	}
	long := strings.Repeat("n", 5000)
	got := names(t, CleanToolList(Marshal([]string{"Bash", long + "1", long + "2"})))
	if len(got) != 2 || got[0] != "Bash" || got[1] != long[:MaxToolNameBytes] {
		t.Errorf("long names: %d names %q", len(got), got)
	}
	many := make([]string, 3*MaxTools)
	for i := range many {
		many[i] = fmt.Sprintf("tool_%06d", i)
	}
	capped := CleanToolList(Marshal(many))
	if got := names(t, capped); len(got) != MaxTools || got[0] != many[0] || got[MaxTools-1] != many[MaxTools-1] {
		t.Errorf("many: %d names, want the first %d", len(got), MaxTools)
	}
	wide := make([]string, MaxTools)
	for i := range wide {
		wide[i] = fmt.Sprintf("%04d_%s", i, strings.Repeat("w", MaxToolNameBytes))
	}
	big := CleanToolList(Marshal(wide))
	if got := names(t, big); len(big) > MaxToolListBytes || len(got) == 0 || got[0] != wide[0][:MaxToolNameBytes] {
		t.Errorf("wide: %d bytes, %d names", len(big), len(got))
	}
	for _, s := range []string{capped, big} {
		if again := CleanToolList(s); again != s {
			t.Error("CleanToolList isn't idempotent")
		}
	}
}

func names(t *testing.T, s string) []string {
	t.Helper()
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %.80s", err, s)
	}
	return out
}

// The tools a call used (Request.ToolUsesJSON) name tools the client chose:
// each name, server and tool is capped as a tool list's names are, and there
// are at most MaxTools of them.
func TestCleanToolUses(t *testing.T) {
	ok := Marshal([]events.ToolCallCount{{Name: "Bash", Tool: "Bash", Kind: "builtin", Count: 2}})
	if got := CleanToolUses(ok); got != ok {
		t.Errorf("clean uses changed: %s", got)
	}
	long := "mcp__" + strings.Repeat("s", 3000) + "__" + strings.Repeat("t", 3000)
	uses := []events.ToolCallCount{{Name: long, Server: strings.Repeat("s", 3000), Tool: strings.Repeat("t", 3000), Kind: "mcp", Count: 1}}
	for i := 0; i < 2*MaxTools; i++ {
		uses = append(uses, events.ToolCallCount{Name: fmt.Sprintf("t%05d", i), Tool: fmt.Sprintf("t%05d", i), Kind: "builtin", Count: 1})
	}
	got := CleanToolUses(Marshal(uses))
	var out []events.ToolCallCount
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != MaxTools || len(out[0].Name) != MaxToolNameBytes || len(out[0].Server) != MaxToolNameBytes ||
		len(out[0].Tool) != MaxToolNameBytes || out[0].Kind != "mcp" || len(got) > MaxToolListBytes {
		t.Errorf("%d uses, the first %d/%d/%d bytes; %d bytes in all", len(out), len(out[0].Name), len(out[0].Server), len(out[0].Tool), len(got))
	}
	if again := CleanToolUses(got); again != got {
		t.Error("CleanToolUses isn't idempotent")
	}
}

// What a call did (Request.DetailJSON) keeps its text, but each value a rollup
// keys by (a tool's name, a command, a file, a subagent type; a tool call's id,
// which its result is found by) is capped as a key must be.
func TestCleanDetail(t *testing.T) {
	prompt := strings.Repeat("words ", 300) // the person's words: kept as the observer cut them
	d := events.CallDetail{
		Calls: []events.ToolCallDetail{{ID: "toolu_1", Tool: "Bash", Commands: []string{"npm test"}, File: "a.go"}},
		Said:  []events.SaidPart{{Role: "user", Text: prompt}}, Prompt: prompt, PromptChars: len(prompt),
		Results: map[string]events.ToolResult{"toolu_0": {Exit: []int{0}}},
	}
	ok := Marshal(d)
	if got := CleanDetail(ok); got != ok {
		t.Errorf("a clean detail changed")
	}
	long := strings.Repeat("p", 5000)
	d.Calls = append(d.Calls, events.ToolCallDetail{ID: long, Tool: long, Commands: []string{long}, File: long, Subagent: long,
		Patches: []events.PatchFile{{File: long, Added: 1}}})
	d.Results[long] = events.ToolResult{Exit: []int{1}}
	got := CleanDetail(Marshal(d))
	var out events.CallDetail
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatal(err)
	}
	c := out.Calls[1]
	if out.Prompt != prompt || out.Said[0].Text != prompt || out.Calls[0].Commands[0] != "npm test" {
		t.Errorf("the text changed")
	}
	if c.ID != CleanID(long) || len(c.Tool) != MaxToolNameBytes || len(c.Commands[0]) != MaxTextBytes ||
		len(c.File) != MaxTextBytes || len(c.Subagent) != MaxTextBytes || len(c.Patches[0].File) != MaxTextBytes {
		t.Errorf("capped call: id %q, tool %d, command %d, file %d, subagent %d, patch %d bytes", c.ID[:min(len(c.ID), 20)],
			len(c.Tool), len(c.Commands[0]), len(c.File), len(c.Subagent), len(c.Patches[0].File))
	}
	if _, ok := out.Results[CleanID(long)]; !ok || len(out.Results) != 2 {
		t.Errorf("results %v: want the long id's under the same id as its call", len(out.Results))
	}
	if again := CleanDetail(got); again != got {
		t.Error("CleanDetail isn't idempotent")
	}
}
