package extproc

import (
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

func reqBody(b []byte, eos bool) *extprocv3.ProcessingRequest {
	return &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{Body: b, EndOfStream: eos}}}
}

func respBody(b []byte, eos bool) *extprocv3.ProcessingRequest {
	return &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseBody{ResponseBody: &extprocv3.HttpBody{Body: b, EndOfStream: eos}}}
}

// The budget counts what in-flight streams hold and returns to zero once the
// transaction is emitted and processed.
func TestBudgetTracksHTTPBuffersAndReleases(t *testing.T) {
	budget := membudget.New(1 << 30)
	proc := events.NewProcessor(&memSink{}, events.ProcessorConfig{BufferSize: 64, Budget: budget})
	srv := New(Config{Processor: proc, Budget: budget, InstanceID: "test"})
	st := &streamState{correlationID: "b-1"}

	srv.handle(st, &extprocv3.ProcessingRequest{ObservabilityMode: true, Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: headers(":authority", "api.anthropic.com", ":method", "POST", ":path", "/v1/messages"),
	}})
	srv.observeBody(st, events.DirInbound, events.PhaseRequestBodyChunk, reqBody(make([]byte, 3000), true).GetRequestBody())
	if got := budget.Held(); got != 3000 {
		t.Fatalf("request buffered: held %d, want 3000", got)
	}
	srv.handle(st, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: headers(":status", "200")}})
	srv.observeBody(st, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(make([]byte, 500), false).GetResponseBody())
	if got := budget.Held(); got != 3500 {
		t.Fatalf("response buffered: held %d, want 3500", got)
	}
	srv.observeBody(st, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(make([]byte, 100), true).GetResponseBody())
	proc.Close() // drains: the complete event's bodies are released after extraction
	if budget.Held() != 0 || budget.Peak() < 3600 {
		t.Fatalf("after completion: held %d peak %d", budget.Held(), budget.Peak())
	}
}

// A WebSocket's partial message is counted while it waits, and released when
// the stream ends, however it ends.
func TestBudgetTracksWebSocketPartialMessage(t *testing.T) {
	budget := membudget.New(1 << 30)
	proc := events.NewProcessor(&memSink{}, events.ProcessorConfig{BufferSize: 64, Budget: budget})
	srv := New(Config{Processor: proc, Budget: budget, InstanceID: "test"})
	st := &streamState{correlationID: "b-2"}
	srv.handle(st, &extprocv3.ProcessingRequest{ObservabilityMode: true, Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: headers(":authority", "chatgpt.com", ":method", "GET", ":path", "/ws", "upgrade", "websocket"),
	}})
	srv.handle(st, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: headers(":status", "101")}})
	frame := wsFrame(make([]byte, 5000), true)
	frame[0] = 0x81                              // uncompressed text
	srv.handle(st, reqBody(frame[:3000], false)) // most of one frame, then silence
	if got := budget.Held(); got != 3000 {
		t.Fatalf("partial frame: held %d, want 3000", got)
	}
	srv.wsClose(st)
	srv.budget.Add(-st.held) // what Process's deferred release does when the stream ends
	st.held = 0
	proc.Close()
	if budget.Held() != 0 {
		t.Fatalf("after close: held %d", budget.Held())
	}
}

// A counted endpoint's bodies are never buffered or parsed (events.StatusCounted):
// the stream holds nothing, the complete event keeps only the sizes, and no
// schema sample is taken. An ordinary endpoint's response is still buffered.
func TestCountedEndpointBuffersNothing(t *testing.T) {
	budget := membudget.New(1 << 30)
	sink, schema := &memSink{}, &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 64, Budget: budget, SchemaSink: schema})
	srv := New(Config{Processor: proc, Budget: budget, InstanceID: "test"})
	page := []byte(`{"plugins":[{"id":"p1","name":"x"}],"pagination":{"next_page_token":"t"}}`)

	st := &streamState{correlationID: "c-1"}
	srv.handle(st, &extprocv3.ProcessingRequest{ObservabilityMode: true, Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: headers(":authority", "chatgpt.com", ":method", "GET", ":path", "/backend-api/ps/plugins/list?scope=GLOBAL&limit=200"),
	}})
	if !st.counted {
		t.Fatal("the plugin directory is a counted endpoint")
	}
	srv.handle(st, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: headers(":status", "200")}})
	srv.observeBody(st, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(page, false).GetResponseBody())
	if st.respBuf != nil || budget.Held() != 0 {
		t.Fatalf("a counted response is never buffered: %d bytes held, buffer %d", budget.Held(), len(st.respBuf))
	}
	srv.observeBody(st, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(page, true).GetResponseBody())

	other := &streamState{correlationID: "c-2"}
	srv.handle(other, &extprocv3.ProcessingRequest{ObservabilityMode: true, Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: headers(":authority", "chatgpt.com", ":method", "GET", ":path", "/backend-api/ps/plugins/installed"),
	}})
	if other.counted {
		t.Fatal("the installed plugins are not counted")
	}
	srv.handle(other, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: headers(":status", "200")}})
	srv.observeBody(other, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(page, false).GetResponseBody())
	if len(other.respBuf) != len(page) {
		t.Fatalf("an ordinary response is buffered: %d", len(other.respBuf))
	}
	srv.observeBody(other, events.DirOutbound, events.PhaseResponseBodyChunk, respBody(nil, true).GetResponseBody())
	proc.Close()

	var complete *events.Event
	for i, e := range sink.ev {
		if e.Phase == events.PhaseComplete && e.CorrelationID == "c-1" {
			complete = &sink.ev[i]
		}
	}
	if complete == nil || complete.ResponseBytes != 2*len(page) || complete.Status != 200 {
		t.Fatalf("the counted call's complete event keeps its sizes and status: %+v", complete)
	}
	for _, e := range schema.ev {
		if e.CorrelationID == "c-1" {
			t.Fatalf("no schema sample for a counted call: %+v", e.SchemaFingerprint)
		}
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after completion", budget.Held())
	}
}
