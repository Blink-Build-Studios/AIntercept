package extproc

import (
	"encoding/base64"
	"strings"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// respHeaders is a response's headers as the observing filter sends them,
// with Envoy's response.code_details attribute ("": none sent).
func respHeaders(eos bool, details string, kv ...string) *extprocv3.ProcessingRequest {
	h := headers(kv...)
	h.EndOfStream = eos
	r := &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: h}}
	if details != "" {
		r.Attributes = map[string]*structpb.Struct{extProcAttributesKey: {Fields: map[string]*structpb.Value{
			"response.code_details": structpb.NewStringValue(details)}}}
	}
	return r
}

var upgradeRequest = []string{":authority", "ws.example.test", ":method", "GET", ":path", "/api/ws/voice",
	"upgrade", "websocket", "connection", "Upgrade", "sec-websocket-version", "13"}

// observeStream runs one observed ext_proc stream to its end (Envoy closing
// it) and returns the rows the observer emitted, in full-interception mode.
func observeStream(t *testing.T, reqs ...*extprocv3.ProcessingRequest) []events.Event {
	t.Helper()
	sink := &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 64})
	srv := New(Config{Processor: proc, InstanceID: "t", KeyHashSalt: "s", CaptureFullBodies: true})
	for _, r := range reqs {
		r.ObservabilityMode = true
	}
	if err := srv.Process(&fakeStream{reqs: reqs}); err != nil {
		t.Fatal(err)
	}
	proc.Close()
	return sink.ev
}

func byPhase(evs []events.Event, p events.Phase) []events.Event {
	var out []events.Event
	for _, e := range evs {
		if e.Phase == p {
			out = append(out, e)
		}
	}
	return out
}

// A refused WebSocket upgrade (any answer but 101, from the upstream or from
// Envoy) is an ordinary call: its response headers, its body if it has one,
// and one complete row with its status, and an error when Envoy answered it
// itself (#156).
func TestRefusedUpgradeIsACall(t *testing.T) {
	const envoyBody = "upstream connect error or disconnect/reset before headers. reset reason: connection failure"
	for _, c := range []struct {
		name      string
		resp      []*extprocv3.ProcessingRequest
		status    int
		body      string
		wantError string // a substring; "": none
	}{
		{name: "400, no body", status: 400,
			resp: []*extprocv3.ProcessingRequest{respHeaders(true, "via_upstream", ":status", "400", "server", "example")}},
		{name: "403 with a body", status: 403, body: "Forbidden",
			resp: []*extprocv3.ProcessingRequest{respHeaders(false, "via_upstream", ":status", "403", "content-type", "text/plain"), respBody([]byte("Forbidden"), true)}},
		{name: "Envoy's own 503", status: 503, body: envoyBody, wantError: "upstream_reset_before_response_started{connection_failure}",
			resp: []*extprocv3.ProcessingRequest{respHeaders(false, "upstream_reset_before_response_started{connection_failure}",
				":status", "503", "content-type", "text/plain"), respBody([]byte(envoyBody), true)}},
		{name: "Envoy's own answer, no body", status: 504, wantError: "response_timeout",
			resp: []*extprocv3.ProcessingRequest{respHeaders(true, "response_timeout", ":status", "504")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := headers(upgradeRequest...)
			evs := observeStream(t, append([]*extprocv3.ProcessingRequest{
				{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: req}}}, c.resp...)...)
			if n := len(byPhase(evs, events.PhaseWSConnection)); n != 0 {
				t.Errorf("%d connection rows; a refused upgrade never became a WebSocket", n)
			}
			hs := byPhase(evs, events.PhaseResponseHeaders)
			if len(hs) != 1 || hs[0].Status != c.status || hs[0].Headers[":status"] == "" {
				t.Fatalf("response headers rows: %+v", hs)
			}
			var got []byte
			for _, e := range byPhase(evs, events.PhaseResponseBodyChunk) {
				b, _ := base64.StdEncoding.DecodeString(e.BodyB64)
				got = append(got, b...)
			}
			if string(got) != c.body {
				t.Errorf("response body %q, want %q", got, c.body)
			}
			done := byPhase(evs, events.PhaseComplete)
			if len(done) != 1 {
				t.Fatalf("%d complete rows, want 1: %+v", len(done), evs)
			}
			e := done[0]
			if e.Status != c.status || e.ResponseBytes != len(c.body) || e.Transport != "" || e.Path != "/api/ws/voice" {
				t.Errorf("complete: status %d, %d bytes, transport %q, path %q", e.Status, e.ResponseBytes, e.Transport, e.Path)
			}
			if c.wantError == "" && e.Error != "" || c.wantError != "" && !strings.Contains(e.Error, c.wantError) {
				t.Errorf("error %q, want %q", e.Error, c.wantError)
			}
			if done[0].Seq <= hs[0].Seq {
				t.Errorf("the complete row (seq %d) before the response headers (seq %d)", done[0].Seq, hs[0].Seq)
			}
		})
	}
}

// A 101 is still a WebSocket: a connection row, no complete row.
func TestAcceptedUpgradeStaysAConnection(t *testing.T) {
	evs := observeStream(t,
		&extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: headers(upgradeRequest...)}},
		respHeaders(false, "via_upstream", ":status", "101", "upgrade", "websocket"))
	conns, done := byPhase(evs, events.PhaseWSConnection), byPhase(evs, events.PhaseComplete)
	if len(conns) != 1 || conns[0].Status != 101 || conns[0].Error != "" || len(done) != 0 {
		t.Fatalf("connection rows %+v, complete rows %+v", conns, done)
	}
}

// Any response whose headers end it completes the call there: Envoy sends
// no body after them.
func TestHeadersOnlyResponseCompletes(t *testing.T) {
	evs := observeStream(t,
		&extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: func() *extprocv3.HttpHeaders {
			h := headers(":authority", "api.example.test", ":method", "OPTIONS", ":path", "/v1/thing")
			h.EndOfStream = true
			return h
		}()}},
		respHeaders(true, "via_upstream", ":status", "204"))
	done := byPhase(evs, events.PhaseComplete)
	if len(done) != 1 || done[0].Status != 204 || done[0].Error != "" {
		t.Fatalf("complete rows %+v", done)
	}
}
