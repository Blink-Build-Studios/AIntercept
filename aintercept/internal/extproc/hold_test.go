package extproc

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	pb "github.com/Blink-Build-Studios/aintercept/aintercept/interceptor/v2"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor/interceptortest"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

// chanStream is an ext_proc stream fed from a channel (closed: EOF), so a
// test can leave a request unfinished for as long as it likes.
type chanStream struct {
	grpc.ServerStream
	in   chan *extprocv3.ProcessingRequest
	sent chan *extprocv3.ProcessingResponse
}

func newChanStream() *chanStream {
	return &chanStream{in: make(chan *extprocv3.ProcessingRequest, 16), sent: make(chan *extprocv3.ProcessingResponse, 16)}
}

func (c *chanStream) Context() context.Context     { return context.Background() }
func (c *chanStream) SetHeader(metadata.MD) error  { return nil }
func (c *chanStream) SendHeader(metadata.MD) error { return nil }
func (c *chanStream) SetTrailer(metadata.MD)       {}
func (c *chanStream) Send(r *extprocv3.ProcessingResponse) error {
	c.sent <- r
	return nil
}
func (c *chanStream) Recv() (*extprocv3.ProcessingRequest, error) {
	r, ok := <-c.in
	if !ok {
		return nil, io.EOF
	}
	return r, nil
}

// next is the next response the server sends, within d.
func (c *chanStream) next(t *testing.T, d time.Duration) *extprocv3.ProcessingResponse {
	t.Helper()
	select {
	case r := <-c.sent:
		return r
	case <-time.After(d):
		t.Fatalf("nothing sent within %v", d)
		return nil
	}
}

// enforcedHeaders starts an enforced stream whose request has a body to come.
func enforcedHeaders(kv ...string) *extprocv3.ProcessingRequest {
	r := eReqHeaders(false, append(append([]string(nil), anthropicCall...), kv...)...)
	r.ProtocolConfig = &extprocv3.ProtocolConfiguration{RequestBodyMode: extprocv3ProcessingModeFullDuplex}
	return r
}

type holdRig struct {
	srv    *Server
	proc   *events.Processor
	sink   *memSink
	stream *chanStream
	done   chan error
}

func startHold(t *testing.T, onError string, hold time.Duration) *holdRig {
	t.Helper()
	sink := &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 256})
	ic := interceptortest.NewClient(t, &interceptortest.Fake{}, interceptor.Config{Deadline: 5 * time.Second, OnError: onError}, nil)
	t.Cleanup(ic.Close)
	r := &holdRig{sink: sink, proc: proc, stream: newChanStream(), done: make(chan error, 1),
		srv: New(Config{Processor: proc, InstanceID: "t", KeyHashSalt: "s", Interceptor: ic, EnforceHoldTimeout: hold})}
	go func() { r.done <- r.srv.Process(r.stream) }()
	return r
}

// end closes the stream and the processor, returning the rows recorded.
func (r *holdRig) end(t *testing.T) []events.Event {
	t.Helper()
	close(r.stream.in)
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never ended")
	}
	r.proc.Close()
	return r.sink.ev
}

// Envoy arms no message timeout in FULL_DUPLEX_STREAMED, so a request whose
// body never finishes would be held (up to 32 MiB) for as long as its client
// liked. At the hold deadline it's refused (onError: deny, the default) with
// a 408 in the provider's own error format, and recorded with it.
func TestEnforceHoldDeadlineRefuses(t *testing.T) {
	r := startHold(t, "deny", 150*time.Millisecond)
	start := time.Now()
	r.stream.in <- enforcedHeaders()
	r.stream.in <- eReqBody(`{"model":"m","messages":[`, false) // and then nothing more
	resp := r.stream.next(t, 3*time.Second)
	im := resp.GetImmediateResponse()
	if im == nil || im.GetStatus().GetCode() != 408 || !strings.Contains(string(im.GetBody()), `"type":"error"`) {
		t.Fatalf("want a 408 in Anthropic's format at the deadline, got %v", resp)
	}
	if took := time.Since(start); took < 150*time.Millisecond {
		t.Fatalf("refused after %v, before the deadline", took)
	}
	r.stream.in <- eReqBody(`]}`, true) // too late: nothing more goes upstream
	completes := 0
	for _, e := range r.end(t) {
		if e.Phase == events.PhaseComplete {
			completes++
			if e.Status != 408 || !strings.Contains(e.Error, "denied by interceptor") {
				t.Fatalf("complete row %+v", e)
			}
		}
	}
	if completes != 1 {
		t.Fatalf("%d complete rows for the refused call, want exactly 1", completes)
	}
}

// With onError: allow, the deadline releases what was held, unevaluated, and
// the rest of the body follows as it comes.
func TestEnforceHoldDeadlineFailsOpenWithOnErrorAllow(t *testing.T) {
	r := startHold(t, "allow", 150*time.Millisecond)
	r.stream.in <- enforcedHeaders()
	r.stream.in <- eReqBody(`{"model":"m",`, false)
	h := r.stream.next(t, 3*time.Second)
	if h.GetRequestHeaders() == nil {
		t.Fatalf("want the request headers released at the deadline, got %v", h)
	}
	if b, eos := streamed(r.stream.next(t, time.Second)); string(b) != `{"model":"m",` || eos {
		t.Fatalf("released %q eos=%v", b, eos)
	}
	r.stream.in <- eReqBody(`"messages":[]}`, true)
	if b, eos := streamed(r.stream.next(t, time.Second)); string(b) != `"messages":[]}` || !eos {
		t.Fatalf("then forwarded %q eos=%v", b, eos)
	}
	r.end(t)
	if n := r.srv.HoldExpired(); n != 1 {
		t.Fatalf("hold deadlines counted %d", n)
	}
}

// A request that arrives in time is unaffected by the deadline.
func TestEnforceHoldDeadlineSparesPromptRequests(t *testing.T) {
	r := startHold(t, "deny", 2*time.Second)
	r.stream.in <- enforcedHeaders()
	r.stream.in <- eReqBody(`{"model":"m","messages":[]}`, true)
	if h := r.stream.next(t, 3*time.Second); h.GetRequestHeaders() == nil {
		t.Fatalf("want the request released, got %v", h)
	}
	if b, eos := streamed(r.stream.next(t, time.Second)); string(b) != `{"model":"m","messages":[]}` || !eos {
		t.Fatalf("forwarded %q eos=%v", b, eos)
	}
	select {
	case extra := <-r.stream.sent:
		t.Fatalf("sent after release: %v", extra)
	case <-time.After(2500 * time.Millisecond): // past the deadline: nothing fires
	}
	r.end(t)
}

// A Content-Length over the enforce body cap is refused with a 413 at the
// request's headers: nothing of its body is held.
func TestEnforceRefusesAnOversizedContentLengthAtOnce(t *testing.T) {
	r := newRig(t, rabbitV2(), interceptor.Config{Content: true, Deadline: 5e9})
	out := r.send(eReqHeaders(false, append(append([]string(nil), anthropicCall...), "content-length", strconv.Itoa(enforceBodyCap+1))...))
	if len(out) != 1 || out[0].GetImmediateResponse().GetStatus().GetCode() != 413 {
		t.Fatalf("want a 413 at the headers, got %v", out)
	}
	if out := r.send(eReqBody(strings.Repeat("x", 1<<10), false)); len(out) != 0 || r.st.enf.reqBody != nil {
		t.Fatalf("the refused request's body was held (%d bytes) or answered: %v", len(r.st.enf.reqBody), out)
	}
	r.send(eReqBody("", true))
	r.proc.Close()
	completes := 0
	for _, e := range r.sink.ev {
		if e.Phase == events.PhaseComplete {
			completes++
			if e.Status != 413 {
				t.Fatalf("complete row status %d, want 413", e.Status)
			}
		}
	}
	if completes != 1 {
		t.Fatalf("%d complete rows for the refused call, want exactly 1", completes)
	}

	ok := newRig(t, rabbitV2(), interceptor.Config{Content: true, Deadline: 5e9})
	if out := ok.send(eReqHeaders(false, append(append([]string(nil), anthropicCall...), "content-length", strconv.Itoa(enforceBodyCap))...)); len(out) != 0 {
		t.Fatalf("a Content-Length at the cap is held as usual, got %v", out)
	}
}

// The body enforce holds for its verdict counts against the memory budget.
func TestEnforceHeldBodyCountsAgainstTheBudget(t *testing.T) {
	budget := membudget.New(1 << 30)
	sink := &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 64, Budget: budget})
	srv := New(Config{Processor: proc, Budget: budget, InstanceID: "t", KeyHashSalt: "s"})
	st := &streamState{correlationID: "c", enforce: true, enf: &enforceState{}}
	srv.enforceHandle(st, eReqHeaders(false, anthropicCall...))
	srv.enforceHandle(st, eReqBody(strings.Repeat("x", 10000), false))
	// The recording buffer holds the chunk, and so does enforce's own.
	if got := budget.Held(); got < 20000 {
		t.Fatalf("held %d; the body enforce holds isn't counted", got)
	}
	srv.enforceHandle(st, eReqBody("", true))
	srv.budget.Add(-st.held) // what Process does when the stream ends
	proc.Close()
	if budget.Held() != 0 {
		t.Fatalf("held %d after the call", budget.Held())
	}
}

// A compressed request enforce decodes for the Interceptor stays charged to
// the memory budget while it's read; one that inflates past the budget goes
// upstream unread (as any body enforce can't read), never decoded whole.
func TestEnforceDecodeCountsAgainstTheBudget(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(`{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("a", 8<<20) + `"}]}`))
	_ = w.Close()
	for _, tc := range []struct {
		name   string
		budget int64
		read   bool
	}{{"room", 256 << 20, true}, {"no room", 1 << 20, false}} {
		t.Run(tc.name, func(t *testing.T) {
			budget := membudget.New(tc.budget)
			events.SetDecodeBudget(budget)
			t.Cleanup(func() { events.SetDecodeBudget(nil) })
			asked, heldWhenAsked := 0, int64(0)
			f := &interceptortest.Fake{Request: func(*pb.RequestMessages) *pb.RequestVerdict {
				asked++
				heldWhenAsked = budget.Held()
				return &pb.RequestVerdict{}
			}}
			r := newRig(t, f, interceptor.Config{Content: true, Deadline: 5e9})
			r.srv.budget = budget
			r.send(eReqHeaders(false, append(append([]string(nil), anthropicCall...), "content-encoding", "gzip")...))
			out := r.send(eReqBody(gz.String(), true))
			if len(out) != 2 || out[1].GetRequestBody() == nil {
				t.Fatalf("want the request released, got %v", out)
			}
			if b, _ := streamed(out[1]); !bytes.Equal(b, gz.Bytes()) {
				t.Fatal("the request was changed")
			}
			if !tc.read {
				if asked != 0 || budget.Peak() > tc.budget {
					t.Fatalf("asked %d times, peak %d: a body past the budget is decoded whole", asked, budget.Peak())
				}
				return
			}
			if asked != 1 || heldWhenAsked < 8<<20 {
				t.Fatalf("asked %d times with %d bytes held: the decoded request isn't counted while it's read", asked, heldWhenAsked)
			}
			r.srv.budget.Add(-r.st.held)
			r.proc.Close()
			if budget.Held() != 0 {
				t.Fatalf("held %d after the call", budget.Held())
			}
		})
	}
}
