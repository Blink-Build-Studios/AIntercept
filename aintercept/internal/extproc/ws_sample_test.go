package extproc

import (
	"strings"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/capture"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

// A WebSocket on an endpoint the catalog doesn't name is sampled once, at its
// close: its first message of each type and direction, cut to the cap. One
// the catalog parses isn't. The messages are a real Codex connection's
// (corpus case openai/codex/model-ws), at a path the catalog doesn't know.
func TestWebSocketSample(t *testing.T) {
	c, err := capture.Load(corpusRoot + "/openai/codex/model-ws")
	if err != nil {
		t.Fatal(err)
	}
	run := func(path string) ([]events.Event, int64) {
		sink, schema := &memSink{}, &memSink{}
		budget := membudget.New(1 << 30)
		proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 1 << 12, SchemaSink: schema, Budget: budget})
		srv := New(Config{Processor: proc, InstanceID: "test", KeyHashSalt: corpusSalt, Budget: budget})
		st := &streamState{correlationID: "ws-sample"}
		hdrs := requestHeaders(c)
		hdrs[":path"] = path
		srv.handle(st, &extprocv3.ProcessingRequest{ObservabilityMode: true,
			Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: headerMap(hdrs, false)}})
		srv.handle(st, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{
			ResponseHeaders: headerMap(c.Response.Headers, false)}})
		replayWS(t, srv, st, c)
		srv.wsClose(st)
		proc.Close()
		srv.budget.Add(-st.held) // the stream's end (Process)
		return schema.ev, budget.Held()
	}

	samples, held := run("/a/path/no/entry/names")
	if len(samples) != 1 {
		t.Fatalf("want one sample for the connection, got %d", len(samples))
	}
	fp := samples[0].SchemaFingerprint
	if fp.Reason != "websocket" || fp.Status != events.SampleUnrecognized || samples[0].Transport != events.TransportWebSocket {
		t.Fatalf("got %+v", fp)
	}
	if fp.Request.Kind != "ws" || len(fp.Request.Messages["response.create"]) != 1 || !fp.Request.Truncated {
		t.Fatalf("the client's response.create, cut at %d bytes: %+v", wsSampleMessageCap, fp.Request)
	}
	if fp.Response.Kind != "ws" || fp.Response.Messages["response.completed"] == nil || len(fp.Response.Messages) < 10 {
		t.Fatalf("the server's message types: %d", len(fp.Response.Messages))
	}
	if held != 0 {
		t.Fatalf("the kept messages are released from the memory budget: %d bytes held", held)
	}

	if samples, _ := run(c.Request.Path); len(samples) != 0 {
		for _, s := range samples {
			if strings.Contains(s.SchemaFingerprint.Reason, "websocket") {
				t.Fatal("a parsed endpoint's connection must not be sampled")
			}
		}
	}
}
