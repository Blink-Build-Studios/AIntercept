package records

import (
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// The trail (docs/PIPELINE.md §2.1): a call's phases as the observer saw
// them, on its call_start and call_end records: each phase's time since the
// call's first row (ms), end-of-stream flags, statuses and body sizes. Never a
// body or a header value.

func trow(id string, p events.Phase, d time.Duration) events.Event {
	return events.Event{CorrelationID: id, TimestampNS: at(d), Phase: p, Host: "api.anthropic.com", Method: "POST",
		Path: "/v1/messages", Headers: map[string]string{"authorization": "[REDACTED]", "x-secret-ish": "value"}}
}

func tchunk(id string, p events.Phase, d time.Duration, n int, eos bool) events.Event {
	e := trow(id, p, d)
	e.Headers, e.Bytes, e.EndOfStream, e.BodyB64 = nil, n, eos, "c2VjcmV0IGJvZHk="
	return e
}

func trespHeaders(id string, d time.Duration, status int, eos bool) events.Event {
	e := trow(id, events.PhaseResponseHeaders, d)
	e.Status, e.EndOfStream = status, eos
	return e
}

// applyAll folds rows in and returns the call records by kind (the last of each).
func applyTrail(t *testing.T, rows ...events.Event) map[string]Record {
	t.Helper()
	a := NewAssembler("inc")
	out := map[string]Record{}
	for i := range rows {
		for _, r := range a.Apply(&rows[i], line(rows[i]), "f") {
			if r.Call != nil {
				out[r.Kind] = r
			}
		}
	}
	return out
}

func TestTrailOfAStreamedCall(t *testing.T) {
	h := trow("c", events.PhaseRequestHeaders, 0)
	h.EnvoyID = "0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55"
	done := trow("c", events.PhaseComplete, 5210*time.Millisecond)
	done.Status, done.EnvoyID = 200, h.EnvoyID
	recs := applyTrail(t, h,
		tchunk("c", events.PhaseRequestBodyChunk, 12*time.Millisecond, 4000, false),
		tchunk("c", events.PhaseRequestBodyChunk, 40*time.Millisecond, 120, true),
		trespHeaders("c", 812*time.Millisecond, 200, false),
		tchunk("c", events.PhaseResponseBodyChunk, 815*time.Millisecond, 100, false),
		tchunk("c", events.PhaseResponseBodyChunk, 2*time.Second, 80000, false),
		tchunk("c", events.PhaseResponseBodyChunk, 5200*time.Millisecond, 111, true),
		done)
	if got, want := recs[KindCallStart].Call.Trail, "H@0 B2/4120!@12-40"; got != want {
		t.Errorf("call_start trail %q, want %q", got, want)
	}
	want := "H@0 B2/4120!@12-40 h200@812 b3/80211!@815-5200 C@5210"
	if got := recs[KindCallEnd].Call.Trail; got != want {
		t.Errorf("call_end trail %q, want %q", got, want)
	}
	for _, k := range []string{KindCallStart, KindCallEnd} {
		if got := recs[k].Call.EnvoyID; got != h.EnvoyID {
			t.Errorf("%s envoy id %q", k, got)
		}
	}
}

// A headers-only answer (a 204, a 304): end of stream on the response
// headers, no body. The trail says so: this is the call the bodiless-response
// bug lost.
func TestTrailOfABodilessAnswer(t *testing.T) {
	h := trow("c", events.PhaseRequestHeaders, 0)
	h.EndOfStream = true
	done := trow("c", events.PhaseComplete, 31*time.Millisecond)
	done.Status = 304
	recs := applyTrail(t, h, trespHeaders("c", 30*time.Millisecond, 304, true), done)
	if got := recs[KindCallEnd].Call.Trail; got != "H!@0 h304!@30 C@31" {
		t.Errorf("trail %q", got)
	}
}

func TestTrailOfADisconnect(t *testing.T) {
	d := trow("c", events.PhaseDisconnect, 3*time.Second)
	d.Error = "context canceled"
	recs := applyTrail(t, trow("c", events.PhaseRequestHeaders, 0),
		tchunk("c", events.PhaseRequestBodyChunk, time.Millisecond, 10, false), d)
	if got := recs[KindCallEnd].Call.Trail; got != "H@0 B1/10@1 D@3000" {
		t.Errorf("trail %q", got)
	}
}

// How a call that didn't complete ended (events.End*, #136) is on its last
// token; one that completed, or a row from before the observer said, has
// none.
func TestTrailSaysHowACallEnded(t *testing.T) {
	cut := trow("c", events.PhaseComplete, 2410*time.Millisecond)
	cut.Status, cut.End = 200, events.EndClientReset
	h := trow("c", events.PhaseRequestHeaders, 0)
	h.EndOfStream = true
	recs := applyTrail(t, h, trespHeaders("c", 30*time.Millisecond, 200, false),
		tchunk("c", events.PhaseResponseBodyChunk, 31*time.Millisecond, 912, false), cut)
	if got, want := recs[KindCallEnd].Call.Trail, "H!@0 h200@30 b1/912@31 C:client_reset@2410"; got != want {
		t.Errorf("trail %q, want %q", got, want)
	}
	for _, c := range []struct{ end, want string }{
		{events.EndClientReset, "H@0 D:client_reset@40"},
		{events.EndTimeout, "H@0 D:timeout@40"},
		{"", "H@0 D@40"},
	} {
		d := trow("d", events.PhaseDisconnect, 40*time.Millisecond)
		d.Error, d.End = "context canceled", c.end
		if got := applyTrail(t, trow("d", events.PhaseRequestHeaders, 0), d)[KindCallEnd].Call.Trail; got != c.want {
			t.Errorf("end %q: trail %q, want %q", c.end, got, c.want)
		}
	}
	done := trow("e", events.PhaseComplete, time.Second)
	done.Status, done.End = 200, events.EndComplete
	if got := applyTrail(t, trow("e", events.PhaseRequestHeaders, 0), done)[KindCallEnd].Call.Trail; got != "H@0 C@1000" {
		t.Errorf("a completed call's trail %q", got)
	}
}

// A disconnect that arrives before its headers (held for them): the trail
// is in the order the rows came.
func TestTrailOfAnEarlyDisconnect(t *testing.T) {
	d := trow("c", events.PhaseDisconnect, 0)
	d.Error = "context canceled"
	recs := applyTrail(t, d, trow("c", events.PhaseRequestHeaders, 2*time.Millisecond))
	if got := recs[KindCallEnd].Call.Trail; got != "D@0 H@2" {
		t.Errorf("trail %q", got)
	}
}

// A complete with no headers seen (they were in a file lost or never read).
func TestTrailOfACompleteAlone(t *testing.T) {
	done := trow("c", events.PhaseComplete, time.Second)
	done.Status = 200
	if got := applyTrail(t, done)[KindCallEnd].Call.Trail; got != "C@0" {
		t.Errorf("trail %q", got)
	}
}

// A WebSocket: its connection's trail counts the turns; each turn's own
// records carry the connection's Envoy id.
func TestTrailOfAWebSocket(t *testing.T) {
	h := wsHdr("w")
	h.EnvoyID = "ws-envoy-id"
	up := trespHeaders("w", 50*time.Millisecond, 101, false)
	s1, e1 := wsTurnStart("w", 1, "th"), wsTurn("w", 1, "th")
	s1.EnvoyID, e1.EnvoyID = h.EnvoyID, h.EnvoyID
	conn := wsConn("w")
	conn.EnvoyID = h.EnvoyID
	a := NewAssembler("inc")
	var recs []Record
	for _, e := range []events.Event{h, up, tchunk("w", events.PhaseRequestBodyChunk, 61*time.Second, 300, false), s1, e1,
		tchunk("w", events.PhaseResponseBodyChunk, 62*time.Second, 900, false), conn} {
		recs = append(recs, a.Apply(&e, line(e), "f")...)
	}
	var connTrail string
	for _, r := range recs {
		if r.Call == nil {
			continue
		}
		if r.Call.EnvoyID != h.EnvoyID {
			t.Errorf("%s %s: envoy id %q", r.Kind, r.CallID, r.Call.EnvoyID)
		}
		if r.Kind == KindWSConnection {
			connTrail = r.Call.Trail
		}
	}
	if want := "H!@0 h101@50 B1/300@61000 T1@60000 b1/900@62000 W@3600000"; connTrail != want {
		t.Errorf("connection trail %q, want %q", connTrail, want)
	}
}

// However many rows a call has, its trail stays small: body chunks are one
// token per direction, and past maxTrailTokens the rest are only counted.
func TestTrailIsBounded(t *testing.T) {
	rows := []events.Event{trow("c", events.PhaseRequestHeaders, 0)}
	for i := 0; i < 10000; i++ {
		rows = append(rows, tchunk("c", events.PhaseRequestBodyChunk, time.Duration(i)*time.Millisecond, 1<<20, false))
	}
	for i := 0; i < 40; i++ { // informational answers, each its own headers token
		rows = append(rows, trespHeaders("c", time.Duration(20000+i)*time.Millisecond, 100, false))
	}
	done := trow("c", events.PhaseComplete, time.Hour)
	done.Status = 200
	rows = append(rows, done)
	got := applyTrail(t, rows...)[KindCallEnd].Call.Trail
	if !strings.HasPrefix(got, "H@0 B10000/10485760000@0-9999 h100@20000 ") || !strings.HasSuffix(got, " +31") {
		t.Errorf("trail %q", got)
	}
	if len(got) > maxTrailBytes {
		t.Errorf("trail of %d bytes, over %d", len(got), maxTrailBytes)
	}
}

// Nothing of a row's content or header values reaches the trail.
func TestTrailCarriesNoContent(t *testing.T) {
	done := trow("c", events.PhaseComplete, time.Second)
	recs := applyTrail(t, trow("c", events.PhaseRequestHeaders, 0),
		tchunk("c", events.PhaseRequestBodyChunk, time.Millisecond, 10, true), done)
	tr := recs[KindCallEnd].Call.Trail
	for _, bad := range []string{"value", "REDACTED", "c2Vj", "secret", "api.anthropic.com", "/v1"} {
		if strings.Contains(tr, bad) {
			t.Errorf("trail %q carries %q", tr, bad)
		}
	}
}
