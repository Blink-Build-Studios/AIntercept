package extproc

import (
	"context"
	"strconv"
	"strings"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor/interceptortest"
)

// endingStream is a fakeStream that ends with err (nil: Envoy closing it,
// io.EOF) once its requests are read.
type endingStream struct {
	fakeStream
	err error
}

func (s *endingStream) Recv() (*extprocv3.ProcessingRequest, error) {
	if len(s.reqs) == 0 && s.err != nil {
		return nil, s.err
	}
	return s.fakeStream.Recv()
}

// canceled is how the stream ends when Envoy resets it rather than closing
// it: which of the two the observer sees is a race in Envoy's close.
var canceled = status.Error(codes.Canceled, context.Canceled.Error())

// streamEnd runs one stream that ends with end (nil: io.EOF) and returns its
// rows. enforce: the stream is from the enforcing filter.
func streamEnd(t *testing.T, enforce bool, end error, reqs ...*extprocv3.ProcessingRequest) []events.Event {
	t.Helper()
	sink := &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 64})
	cfg := Config{Processor: proc, InstanceID: "t", KeyHashSalt: "s"}
	if enforce {
		ic := interceptortest.NewClient(t, &interceptortest.Fake{}, interceptor.Config{Deadline: 5e9}, nil)
		t.Cleanup(ic.Close)
		cfg.Interceptor = ic
		reqs[0].ProtocolConfig = &extprocv3.ProtocolConfiguration{RequestBodyMode: extprocv3ProcessingModeFullDuplex}
	} else {
		for _, r := range reqs {
			r.ObservabilityMode = true
		}
	}
	srv := New(cfg)
	err := srv.Process(&endingStream{fakeStream: fakeStream{reqs: reqs}, err: end})
	if end == nil && err != nil {
		t.Fatalf("stream closed by Envoy: %v", err)
	}
	proc.Close()
	return sink.ev
}

func modelRequest() []*extprocv3.ProcessingRequest {
	return []*extprocv3.ProcessingRequest{eReqHeaders(false, anthropicCall...), eReqBody(`{"model":"m","messages":[]}`, true)}
}

// A response cut short (the client went away mid-body, a long poll it ended)
// still completes the call when the stream ends: its status, the bytes that
// came, and no error, however Envoy ended the stream (#169).
func TestStreamEndCompletesAStartedResponse(t *testing.T) {
	for _, mode := range []struct {
		name    string
		enforce bool
	}{{"observe", false}, {"enforce", true}} {
		for _, end := range []struct {
			name string
			err  error
		}{{"closed", nil}, {"reset", canceled}} {
			t.Run(mode.name+"/"+end.name, func(t *testing.T) {
				evs := streamEnd(t, mode.enforce, end.err, append(modelRequest(),
					respHeaders(false, "via_upstream", ":status", "200", "content-type", "text/event-stream"),
					respBody([]byte("event: message_start\ndata: {}\n\n"), false))...)
				done := byPhase(evs, events.PhaseComplete)
				if len(done) != 1 {
					t.Fatalf("%d complete rows, want 1: %+v", len(done), evs)
				}
				c := done[0]
				if c.Status != 200 || c.Error != "" || c.ResponseBytes != 31 || c.ResponseStartNS == 0 {
					t.Errorf("complete: status %d, error %q, %d bytes, response start %d", c.Status, c.Error, c.ResponseBytes, c.ResponseStartNS)
				}
				if mode.enforce && c.InterceptMode != "enforce" {
					t.Errorf("intercept mode %q", c.InterceptMode)
				}
			})
		}
	}
}

// A headers-only answer Envoy reset rather than closed is that answer, not
// a failure: before v0.6.10 a 304 was recorded as "context canceled".
func TestStreamResetAfterHeadersOnlyResponse(t *testing.T) {
	evs := streamEnd(t, false, canceled,
		eReqHeaders(true, ":authority", "api.example.test", ":method", "GET", ":path", "/v1/thing", "if-none-match", `"abc"`),
		respHeaders(false, "via_upstream", ":status", "304", "etag", `"abc"`))
	done := byPhase(evs, events.PhaseComplete)
	if len(done) != 1 || done[0].Status != 304 || done[0].Error != "" {
		t.Fatalf("complete rows %+v", done)
	}
}

// A stream that ends before any response leaves a disconnect row, whose
// error ends the call: the client went away while its request was in
// flight, or Envoy reset the stream.
func TestStreamEndBeforeAnyResponseIsADisconnect(t *testing.T) {
	for _, c := range []struct {
		name    string
		enforce bool
		err     error
		want    string // a substring of the disconnect's error
	}{
		{"observe/closed", false, nil, "before any response"},
		{"observe/reset", false, canceled, "context canceled"},
		{"enforce/closed", true, nil, "before any response"},
		{"enforce/reset", true, canceled, "context canceled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			evs := streamEnd(t, c.enforce, c.err, modelRequest()...)
			if done := byPhase(evs, events.PhaseComplete); len(done) != 0 {
				t.Fatalf("complete rows %+v for a call with no response", done)
			}
			gone := byPhase(evs, events.PhaseDisconnect)
			if len(gone) != 1 || !strings.Contains(gone[0].Error, c.want) {
				t.Fatalf("disconnect rows %+v, want one with %q", gone, c.want)
			}
			if gone[0].Seq <= byPhase(evs, events.PhaseRequestHeaders)[0].Seq {
				t.Errorf("the disconnect before the request headers")
			}
		})
	}
}

// A client that goes away mid-upload ends its call the same way.
func TestStreamEndMidUploadIsADisconnect(t *testing.T) {
	evs := streamEnd(t, false, nil, eReqHeaders(false, anthropicCall...), eReqBody(`{"model":"m","mess`, false))
	if gone := byPhase(evs, events.PhaseDisconnect); len(gone) != 1 || gone[0].Error == "" {
		t.Fatalf("disconnect rows %+v", gone)
	}
}

// A stream that ends after its call completed adds nothing when Envoy
// closes it, and nothing that ends the call twice.
func TestStreamEndAfterCompleteAddsNoCall(t *testing.T) {
	for _, end := range []error{nil, canceled} {
		evs := streamEnd(t, false, end, append(modelRequest(),
			respHeaders(false, "via_upstream", ":status", "200"), respBody([]byte(`{}`), true))...)
		if done := byPhase(evs, events.PhaseComplete); len(done) != 1 || done[0].Status != 200 || done[0].Error != "" {
			t.Fatalf("end %v: complete rows %+v", end, done)
		}
		if gone := byPhase(evs, events.PhaseDisconnect); end == nil && len(gone) != 0 {
			t.Fatalf("closed after complete: disconnect rows %+v", gone)
		}
	}
}

// A stream with nothing on it records nothing.
func TestEmptyStreamRecordsNothing(t *testing.T) {
	if evs := streamEnd(t, false, nil); len(evs) != 0 {
		t.Fatalf("rows for an empty stream: %+v", evs)
	}
}

// A WebSocket's end is its connection row, never a complete or a
// disconnect for the upgrade, when Envoy closes it.
func TestStreamEndOfAWebSocketIsItsConnection(t *testing.T) {
	evs := streamEnd(t, false, nil,
		&extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: headers(upgradeRequest...)}},
		respHeaders(false, "via_upstream", ":status", "101", "upgrade", "websocket"))
	if n := len(byPhase(evs, events.PhaseWSConnection)); n != 1 {
		t.Fatalf("%d connection rows", n)
	}
	if n, m := len(byPhase(evs, events.PhaseComplete)), len(byPhase(evs, events.PhaseDisconnect)); n+m != 0 {
		t.Fatalf("%d complete and %d disconnect rows for a WebSocket", n, m)
	}
}

// Every answer whose headers end it completes there, observed or enforced,
// with its status and no error: Envoy sends no body after them (#169).
func TestHeadersOnlyAnswersComplete(t *testing.T) {
	get := func(extra ...string) *extprocv3.ProcessingRequest {
		return eReqHeaders(true, append([]string{":authority", "api.example.test", ":method", "GET", ":path", "/v1/thing"}, extra...)...)
	}
	for _, c := range []struct {
		name   string
		req    *extprocv3.ProcessingRequest
		status int
		resp   []string
	}{
		{"304", get("if-none-match", `"abc"`), 304, []string{"etag", `"abc"`}},
		{"204", get(), 204, nil},
		{"202 with no body", get(), 202, []string{"content-length", "0"}},
		{"401 with no body", get(), 401, []string{"www-authenticate", "Bearer"}},
		{"HEAD", eReqHeaders(true, ":authority", "api.example.test", ":method", "HEAD", ":path", "/v1/thing"), 200, []string{"content-length", "512"}},
	} {
		for _, enforce := range []bool{false, true} {
			t.Run(c.name+map[bool]string{false: "/observe", true: "/enforce"}[enforce], func(t *testing.T) {
				evs := streamEnd(t, enforce, nil, proto.Clone(c.req).(*extprocv3.ProcessingRequest),
					respHeaders(true, "via_upstream", append([]string{":status", strconv.Itoa(c.status)}, c.resp...)...))
				done := byPhase(evs, events.PhaseComplete)
				if len(done) != 1 || done[0].Status != c.status || done[0].Error != "" || done[0].ResponseBytes != 0 {
					t.Fatalf("complete rows %+v", done)
				}
				if gone := byPhase(evs, events.PhaseDisconnect); len(gone) != 0 {
					t.Fatalf("disconnect rows %+v", gone)
				}
			})
		}
	}
}
