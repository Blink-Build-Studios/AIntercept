package extproc

import (
	"bytes"
	"strings"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor/interceptortest"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// rawFile collects a records sink's members: the call's raw file.
type rawFile struct{ b bytes.Buffer }

func (f *rawFile) Write(m []byte) error { _, err := f.b.Write(m); return err }

// endCall runs one stream to its end (end nil: Envoy closing it) and returns
// its rows, the server (its counters), and its call's record in the raw file
// the observer writes: the call_end in the call's own member, with its rows.
func endCall(t *testing.T, enforce bool, end error, reqs ...*extprocv3.ProcessingRequest) ([]events.Event, *Server, *records.Record) {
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
	_ = srv.Process(&endingStream{fakeStream: fakeStream{reqs: reqs}, err: end})
	proc.Close()

	var raw rawFile
	rs := records.NewSink(records.SinkConfig{Raw: &raw, Incarnation: "t"})
	for _, e := range sink.ev {
		if err := rs.Emit(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := rs.Flush(); err != nil {
		t.Fatal(err)
	}
	recs, ranges, err := records.ReadRawFile(raw.b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	member := map[string]bool{}
	for _, r := range ranges {
		member[r.CallID] = true
	}
	var call *records.Record
	for i := range recs {
		if r := &recs[i]; r.Kind == records.KindCallEnd {
			if call != nil {
				t.Fatalf("two call_end records: %+v, %+v", call, r)
			}
			if !member[r.CallID] {
				t.Fatalf("call_end %s has no member of its own in the raw file: no rows", r.CallID)
			}
			call = r
		}
	}
	return sink.ev, srv, call
}

// ending is the row that ended the call: its complete, else its disconnect.
func ending(t *testing.T, evs []events.Event) events.Event {
	t.Helper()
	if done := byPhase(evs, events.PhaseComplete); len(done) == 1 {
		return done[0]
	}
	gone := byPhase(evs, events.PhaseDisconnect)
	if len(gone) != 1 {
		t.Fatalf("no row ends the call: %+v", evs)
	}
	return gone[0]
}

// Every call that ends without its response reaching its end leaves a call
// record with a raw member: the phases seen (its trail) and how it ended
// (the ending row's end, the trail's last token), and its status only when
// response headers came (#136). The three ways a client cuts a call off, each
// whether Envoy closes or resets the stream, observed and enforced.
func TestCutOffCallsKeepTheirRawRecordAndEnd(t *testing.T) {
	cases := []struct {
		name   string
		reqs   func() []*extprocv3.ProcessingRequest
		phase  events.Phase
		status int64
		trail  string // the trail's phases, without times
	}{
		{"unary cancelled before the response", modelRequest, events.PhaseDisconnect, 0, "H B1/27! D:client_reset"},
		{"stream reset mid-body", func() []*extprocv3.ProcessingRequest {
			return append(modelRequest(), respHeaders(false, "via_upstream", ":status", "200", "content-type", "text/event-stream"),
				respBody([]byte("event: message_start\ndata: {}\n\n"), false))
		}, events.PhaseComplete, 200, "H B1/27! h200 b1/31 C:client_reset"},
		{"long poll closed", func() []*extprocv3.ProcessingRequest {
			return []*extprocv3.ProcessingRequest{eReqHeaders(true, ":authority", "api.example.test", ":method", "GET", ":path", "/v1/sessions/watch")}
		}, events.PhaseDisconnect, 0, "H! D:client_reset"},
	}
	for _, c := range cases {
		for _, enforce := range []bool{false, true} {
			for _, end := range []struct {
				name string
				err  error
			}{{"closed", nil}, {"reset", canceled}} {
				mode := map[bool]string{false: "observe", true: "enforce"}[enforce]
				t.Run(c.name+"/"+mode+"/"+end.name, func(t *testing.T) {
					evs, srv, call := endCall(t, enforce, end.err, c.reqs()...)
					e := ending(t, evs)
					if e.Phase != c.phase || e.End != events.EndClientReset {
						t.Errorf("ending row %s, end %q; want %s, %q", e.Phase, e.End, c.phase, events.EndClientReset)
					}
					if call == nil {
						t.Fatal("no call_end record")
					}
					if call.Call.Status != c.status {
						t.Errorf("status %d, want %d", call.Call.Status, c.status)
					}
					if got := phasesOf(call.Call.Trail); got != c.trail {
						t.Errorf("trail %q (%q), want %q", got, call.Call.Trail, c.trail)
					}
					if n := srv.Ends()[events.EndClientReset]; n != 1 {
						t.Errorf("ends %v, want one client_reset", srv.Ends())
					}
				})
			}
		}
	}
}

// phasesOf is a trail without its times.
func phasesOf(trail string) string {
	toks := strings.Fields(trail)
	for i, tok := range toks {
		toks[i], _, _ = strings.Cut(tok, "@")
	}
	return strings.Join(toks, " ")
}

// A call whose response reaches its end completed, unless Envoy answered it
// itself because the upstream reset or a timeout ran out: its response's
// code details say which.
func TestCallEndFromEnvoysDetails(t *testing.T) {
	for _, c := range []struct {
		details, end, last string
		status             string
	}{
		{"via_upstream", events.EndComplete, "C", "200"},
		{"", events.EndComplete, "C", "200"},
		{"upstream_reset_before_response_started{connection_failure}", events.EndUpstreamReset, "C:upstream_reset", "503"},
		{"upstream_reset_before_response_started{remote_reset}", events.EndUpstreamReset, "C:upstream_reset", "503"},
		{"response_timeout", events.EndTimeout, "C:timeout", "504"},
		{"stream_idle_timeout", events.EndTimeout, "C:timeout", "504"},
		{"upstream_per_try_timeout", events.EndTimeout, "C:timeout", "504"},
		{"direct_response", events.EndComplete, "C", "200"},
	} {
		t.Run(c.details, func(t *testing.T) {
			evs, srv, call := endCall(t, false, nil, append(modelRequest(),
				respHeaders(false, c.details, ":status", c.status), respBody([]byte(`{}`), true))...)
			if e := ending(t, evs); e.Phase != events.PhaseComplete || e.End != c.end {
				t.Errorf("ending row %s, end %q; want complete, %q", e.Phase, e.End, c.end)
			}
			toks := strings.Fields(phasesOf(call.Call.Trail))
			if last := toks[len(toks)-1]; last != c.last {
				t.Errorf("trail %q ends %q, want %q", call.Call.Trail, last, c.last)
			}
			if srv.Ends()[c.end] != 1 {
				t.Errorf("ends %v, want one %s", srv.Ends(), c.end)
			}
		})
	}
}

// A stream reset after its call ended adds a disconnect row as the stream's
// own record, but neither ends the call again nor counts.
func TestEndCountedOnce(t *testing.T) {
	_, srv, call := endCall(t, false, canceled, append(modelRequest(),
		respHeaders(false, "via_upstream", ":status", "200"), respBody([]byte(`{}`), true))...)
	if ends := srv.Ends(); ends[events.EndComplete] != 1 || ends[events.EndClientReset]+ends[events.EndUpstreamReset]+ends[events.EndTimeout] != 0 {
		t.Errorf("ends %v, want one complete", ends)
	}
	if !strings.HasSuffix(phasesOf(call.Call.Trail), " C") {
		t.Errorf("trail %q", call.Call.Trail)
	}
}
