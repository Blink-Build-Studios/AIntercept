package events

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

// collectSink keeps every event it's given.
type collectSink struct {
	mu sync.Mutex
	ev []Event
}

func (c *collectSink) Emit(e Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ev = append(c.ev, e)
	return nil
}
func (c *collectSink) Flush() error { return nil }

func (c *collectSink) complete(t *testing.T) Event {
	t.Helper()
	for _, e := range c.ev {
		if e.Phase == PhaseComplete {
			return e
		}
	}
	t.Fatal("no complete event")
	return Event{}
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// bombCall is a complete event whose gzip request body is small on the wire
// and decodes to a request with one tool named by n bytes, charged to budget
// as the ext_proc server charges a body it hands to the processor.
func bombCall(t *testing.T, budget *membudget.Budget, n int) Event {
	t.Helper()
	plain := []byte(`{"model":"m","tools":[{"name":"` + strings.Repeat("a", n) + `"}],"messages":[]}`)
	gz := gzipped(t, plain)
	if len(gz) > n/100 {
		t.Fatalf("the body should compress well: %d of %d", len(gz), n)
	}
	e := Event{Phase: PhaseComplete, CorrelationID: "bomb", Host: "api.anthropic.com", Method: "POST", Path: "/v1/messages", Status: 200}
	e.AttachBodies(gz, nil, "", nil)
	e.AttachRequestHeaders(map[string]string{"content-encoding": "gzip"})
	budget.Add(int64(len(gz)))
	e.Hold(int64(len(gz)))
	return e
}

// withDecodeBudget sets the decode budget for one test.
func withDecodeBudget(t *testing.T, b *membudget.Budget) {
	t.Helper()
	SetDecodeBudget(b)
	t.Cleanup(func() { SetDecodeBudget(nil) })
}

// A compressed body's decoded bytes count against the memory budget while
// they're held, and are released with the event.
func TestDecodedBytesCountAgainstTheBudget(t *testing.T) {
	budget := membudget.New(256 << 20)
	withDecodeBudget(t, budget)
	sink := &collectSink{}
	p := NewProcessor(sink, ProcessorConfig{BufferSize: 4, Budget: budget})
	p.Offer(bombCall(t, budget, 8<<20))
	p.Close()
	if budget.Peak() < 8<<20 {
		t.Fatalf("peak %d: the 8 MiB the body decoded to was never counted", budget.Peak())
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after the event was processed", budget.Held())
	}
}

// A small compressed body that inflates past what the budget has room for
// stops decoding at the budget: the observer never holds more than its
// budget for it, the call is still recorded (without what the cut body
// would have yielded), and the cut is counted.
func TestDecodeStopsAtTheBudget(t *testing.T) {
	budget := membudget.New(1 << 20)
	withDecodeBudget(t, budget)
	before := DecodeStatsNow().Refused
	sink := &collectSink{}
	p := NewProcessor(sink, ProcessorConfig{BufferSize: 4, Budget: budget})
	p.Offer(bombCall(t, budget, 8<<20))
	p.Close()
	if budget.Peak() > 1<<20 {
		t.Fatalf("peak %d past the 1 MiB budget", budget.Peak())
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after the event was processed", budget.Held())
	}
	e := sink.complete(t)
	if len(e.ToolsAvailable) != 0 {
		t.Fatalf("a body cut at the budget is unreadable, yet it yielded tools (first name %d bytes)", len(e.ToolsAvailable[0].Name))
	}
	if DecodeStatsNow().Refused == before {
		t.Fatal("the cut decode wasn't counted")
	}
}

// The strict decoder (enforce and the Interceptor read requests with it)
// fails rather than return a body cut at the budget.
func TestStrictDecodeFailsAtTheBudget(t *testing.T) {
	budget := membudget.New(1 << 20)
	withDecodeBudget(t, budget)
	gz := gzipped(t, bytes.Repeat([]byte("a"), 4<<20))
	if _, err := DecodeBody(gz, "gzip"); err != ErrUndecodable {
		t.Fatalf("err %v, want ErrUndecodable", err)
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after a failed decode", budget.Held())
	}
	small := gzipped(t, []byte(`{"a":1}`))
	if out, err := DecodeBody(small, "gzip"); err != nil || string(out) != `{"a":1}` {
		t.Fatalf("a small body: %q %v", out, err)
	}
}

// toolsBody is a request declaring n tools, the first named by a long name,
// with a history that calls a long-named tool.
func toolsBody(n int, long string) []byte {
	var b strings.Builder
	b.WriteString(`{"model":"m","metadata":{"user_id":"` + strings.Repeat("u", 100<<10) + `"},"tools":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		name := fmt.Sprintf("mcp__server__tool_%05d", i)
		if i == 0 {
			name = long
		}
		b.WriteString(`{"name":"` + name + `"}`)
	}
	b.WriteString(`],"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"` + long + `","input":{}}]}]}`)
	return []byte(b.String())
}

func capCall(body []byte) Event {
	e := Event{Phase: PhaseComplete, CorrelationID: "caps", Host: "api.anthropic.com", Method: "POST", Path: "/v1/messages", Status: 200,
		Auth: &AuthIdentity{Email: strings.Repeat("e", 50<<10) + "@example.com"}}
	e.AttachBodies(body, nil, "", nil)
	e.AttachRequestHeaders(map[string]string{"user-agent": "claude-cli/9.9.9 " + strings.Repeat("x", 100<<10)})
	return e
}

// What the observer records of a value a client sends is capped: tool names,
// the tool list's length and total size, header values and text fields. The
// cut is deterministic (the same input records the same row) and counted.
func TestRecordedFieldsAreCapped(t *testing.T) {
	long := "mcp__srv__" + strings.Repeat("é", 20<<10) // multi-byte: cut on a rune boundary
	body := toolsBody(5000, long)
	run := func() (Event, Event, Stats) {
		sink := &collectSink{}
		p := NewProcessor(sink, ProcessorConfig{BufferSize: 8})
		p.Offer(Event{Phase: PhaseRequestHeaders, CorrelationID: "caps", Headers: map[string]string{
			"user-agent": strings.Repeat("h", 100<<10), "x-big-" + strings.Repeat("k", 1<<10): "v"}})
		p.Offer(Event{Phase: PhaseRequestBodyChunk, CorrelationID: "caps", BodyB64: strings.Repeat("QUJD", 64<<10)})
		p.Offer(capCall(body))
		p.Close()
		var hdr Event
		for _, e := range sink.ev {
			if e.Phase == PhaseRequestHeaders {
				hdr = e
			}
			if e.Phase == PhaseRequestBodyChunk && len(e.BodyB64) != 4*(64<<10) {
				t.Fatalf("a recorded body (full interception) is never cut: %d bytes", len(e.BodyB64))
			}
		}
		return sink.complete(t), hdr, p.Stats()
	}
	e, hdr, stats := run()
	lim := DefaultLimits
	if n := len(e.ToolsAvailable); n == 0 || n > lim.Tools {
		t.Fatalf("%d tools recorded; want 1..%d", n, lim.Tools)
	}
	total := 0
	for _, tr := range e.ToolsAvailable {
		for _, s := range []string{tr.Name, tr.Server, tr.Tool} {
			if len(s) > lim.ToolNameBytes || !utf8.ValidString(s) {
				t.Fatalf("tool field %d bytes (valid UTF-8 %v); cap %d", len(s), utf8.ValidString(s), lim.ToolNameBytes)
			}
		}
		total += len(tr.Name)
	}
	if total > lim.ToolListBytes {
		t.Fatalf("tool list %d bytes; cap %d", total, lim.ToolListBytes)
	}
	if !strings.HasPrefix(long, e.ToolsAvailable[0].Name) || e.ToolsAvailable[1].Name != "mcp__server__tool_00001" {
		t.Fatalf("the list keeps its order, each name cut to its prefix: %q, %q", e.ToolsAvailable[0].Name[:20], e.ToolsAvailable[1].Name)
	}
	if len(e.ToolCalls) != 1 || len(e.ToolCalls[0].Name) > lim.ToolNameBytes || e.ToolCalls[0].Count != 1 {
		t.Fatalf("tool calls %+v", e.ToolCalls)
	}
	if len(e.UserID) > lim.TextBytes || len(e.Auth.Email) > lim.TextBytes || len(e.Client["user-agent"]) > lim.HeaderValueBytes {
		t.Fatalf("text fields: user_id %d, email %d, client user-agent %d", len(e.UserID), len(e.Auth.Email), len(e.Client["user-agent"]))
	}
	if !strings.HasPrefix(e.Client["user-agent"], "claude-cli/9.9.9 ") {
		t.Fatalf("a header value keeps its prefix: %q", e.Client["user-agent"][:20])
	}
	if len(hdr.Headers["user-agent"]) > lim.HeaderValueBytes {
		t.Fatalf("a header row's value: %d bytes", len(hdr.Headers["user-agent"]))
	}
	for k := range hdr.Headers {
		if len(k) > lim.HeaderValueBytes {
			t.Fatalf("header name %d bytes", len(k))
		}
	}
	if stats.Capped < 2 {
		t.Fatalf("capped rows counted %d, want the header row and the call", stats.Capped)
	}
	again, _, _ := run()
	if fmt.Sprint(again.ToolsAvailable) != fmt.Sprint(e.ToolsAvailable) || again.UserID != e.UserID {
		t.Fatal("the same input recorded differently")
	}
}

// A tool list under every cap is recorded whole.
func TestOrdinaryToolListIsUncut(t *testing.T) {
	sink := &collectSink{}
	p := NewProcessor(sink, ProcessorConfig{BufferSize: 8})
	e := Event{Phase: PhaseComplete, CorrelationID: "ok", Host: "api.anthropic.com", Method: "POST", Path: "/v1/messages", Status: 200}
	e.AttachBodies([]byte(`{"model":"m","tools":[{"name":"Bash"},{"name":"mcp__github__create_issue"}],"messages":[]}`), nil, "", nil)
	p.Offer(e)
	p.Close()
	got := sink.complete(t)
	if len(got.ToolsAvailable) != 2 || got.ToolsAvailable[1].Name != "mcp__github__create_issue" || p.Stats().Capped != 0 {
		t.Fatalf("tools %+v, capped %d", got.ToolsAvailable, p.Stats().Capped)
	}
}
