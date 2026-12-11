//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// goneCall is a call a client cuts off: a request for /slow to host, tagged
// id, that it gives up on before any answer (first ""), or once the answer's
// headers and the body's first piece have come. GET sends no body (a long
// poll); reset ends the connection with a TCP reset rather than closing it.
type goneCall struct {
	id, host, method, first string
	reset                   bool
}

// hangUp sends c's request and goes away.
func hangUp(t *testing.T, c goneCall) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", envoyAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c.reset {
			_ = conn.(*net.TCPConn).SetLinger(0) // the close sends a reset
		}
		conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	path := "/slow?wait_ms=5000"
	if c.first != "" {
		path += "&first=" + c.first
	}
	req := c.method + " " + path + " HTTP/1.1\r\nHost: " + c.host + "\r\nx-e2e-id: " + c.id + "\r\n"
	if c.method == "GET" {
		req += "\r\n"
	} else {
		body := `{"hello":"there"}`
		req += "content-type: application/json\r\ncontent-length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	}
	_, _ = io.WriteString(conn, req)
	if c.first == "" {
		time.Sleep(500 * time.Millisecond) // the request is upstream, its answer not yet
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("%s: %v", c.id, err)
	}
	got := make([]byte, len(c.first))
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != c.first {
		t.Fatalf("%s: %q %v, want the first piece %q", c.id, got, err, c.first)
	}
}

// clientResets is the observer's count of calls cut off by their client
// (/stats call_ends, #136).
func clientResets(t *testing.T) uint64 {
	t.Helper()
	resp, err := http.Get(statsURL)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	defer resp.Body.Close()
	var s struct {
		CallEnds map[string]uint64 `json:"call_ends"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil || s.CallEnds == nil {
		t.Fatalf("stats: no call_ends (%v)", err)
	}
	return s.CallEnds[events.EndClientReset]
}

// A client that goes away still ends its call (#169), and the call says how
// it ended (#136): a unary call cancelled before any answer, a streamed
// answer reset in the middle, and a long poll closed, each through the
// observing and the enforcing filter. Before any answer: a disconnect row,
// whose error ends the call with no status. Mid-answer: the complete row,
// with the status and the bytes that came. Either way the row's end is
// client_reset, the call's raw member holds its call_end, whose trail ends
// with the cut, and /stats counts it.
func TestClientGoneRecorded(t *testing.T) {
	run := tag(t)
	var cases []goneCall
	for _, mode := range []string{"observe", "enforce"} {
		host := mode + ".test"
		cases = append(cases,
			goneCall{id: run + "-before-" + mode, host: host, method: "POST"},
			goneCall{id: run + "-cancel-" + mode, host: host, method: "POST", reset: true},
			goneCall{id: run + "-mid-" + mode, host: host, method: "POST", first: "hello"},
			goneCall{id: run + "-reset-mid-" + mode, host: host, method: "POST", first: "hello", reset: true},
			goneCall{id: run + "-long-poll-" + mode, host: host, method: "GET"},
		)
	}
	resets := clientResets(t)
	for _, c := range cases {
		hangUp(t, c)
	}

	corr := map[string]string{} // x-e2e-id -> correlation id
	var evs []events.Event
	ended := func(id string) bool {
		for _, e := range evs {
			if e.CorrelationID == id && (e.Phase == events.PhaseDisconnect || e.Phase == events.PhaseComplete) {
				return true
			}
		}
		return false
	}
	waitUntil(t, 30*time.Second, "each call's end", func() bool {
		evs = readEvents(t)
		for _, e := range evs {
			if id := e.Headers["x-e2e-id"]; e.Phase == events.PhaseRequestHeaders && strings.HasPrefix(id, run) {
				corr[id] = e.CorrelationID
			}
		}
		for _, c := range cases {
			if !ended(corr[c.id]) {
				return false
			}
		}
		return true
	})
	for _, c := range cases {
		id := corr[c.id]
		var gone []events.Event
		for _, e := range evs {
			if e.CorrelationID == id && e.Phase == events.PhaseDisconnect {
				gone = append(gone, e)
			}
		}
		done := completeOf(evs, id)
		if c.first == "" {
			if done != nil {
				t.Errorf("%s: a complete row %+v for a call with no answer", c.id, done)
			}
			if len(gone) != 1 || gone[0].Error == "" || gone[0].End != events.EndClientReset {
				t.Errorf("%s: disconnect rows %+v, want one with an error, cut off by the client", c.id, gone)
			} else {
				t.Logf("%s: the stream ended with %q", c.id, gone[0].Error)
			}
			continue
		}
		if done == nil || done.Status != 200 || done.Error != "" || done.ResponseBytes < len(c.first) || done.End != events.EndClientReset {
			t.Errorf("%s: complete row %+v, want status 200, no error, the first piece's bytes, cut off by the client", c.id, done)
		}
		if len(gone) > 0 {
			t.Logf("%s: the stream was reset (%q) after the complete row", c.id, gone[0].Error)
		}
	}
	if n := clientResets(t) - resets; n < uint64(len(cases)) {
		t.Errorf("/stats call_ends.client_reset rose by %d, want at least %d", n, len(cases))
	}

	// Object storage: each call's member, holding its call_end: its status
	// (none without an answer) and its trail, which ends with the cut.
	s3c := s3Client(t)
	waitUntil(t, 2*time.Minute, "each call's raw member", func() bool {
		got := rawCalls(t, s3c)
		for _, c := range cases {
			r, ok := got[corr[c.id]]
			if !ok {
				return false
			}
			if want := map[bool]int64{true: 0, false: 200}[c.first == ""]; r.Status != want || !cutOff(r.Trail) {
				t.Fatalf("%s: raw call_end status %d, trail %q; want %d, ending cut off by the client", c.id, r.Status, r.Trail, want)
			}
		}
		return true
	})
}

// cutOff reports whether a trail's last token is a call's end cut off by
// its client (C:client_reset or D:client_reset).
func cutOff(trail string) bool {
	toks := strings.Fields(trail)
	return len(toks) > 0 && strings.Contains(toks[len(toks)-1], ":"+events.EndClientReset+"@")
}
