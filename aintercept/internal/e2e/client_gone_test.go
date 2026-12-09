//go:build e2e

package e2e

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// hangUp sends a request for /slow to host, tagged id, and goes away: before
// any answer (first ""), or once its headers and the body's first piece
// have come.
func hangUp(t *testing.T, host, id, first string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", envoyAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	body := `{"hello":"there"}`
	path := "/slow?wait_ms=5000"
	if first != "" {
		path += "&first=" + first
	}
	_, _ = io.WriteString(c, "POST "+path+" HTTP/1.1\r\nHost: "+host+"\r\nx-e2e-id: "+id+
		"\r\ncontent-type: application/json\r\ncontent-length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	if first == "" {
		time.Sleep(500 * time.Millisecond) // the request is upstream, its answer not yet
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	got := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != first {
		t.Fatalf("%s: %q %v, want the first piece %q", id, got, err, first)
	}
}

// A client that goes away still ends its call (#169). Before any answer: a
// disconnect row, whose error ends the call with no status. Mid-answer: the
// complete row, with the status and the bytes that came, and no error. Both
// through the observing and the enforcing filter, each with its raw member.
func TestClientGoneRecorded(t *testing.T) {
	run := tag(t)
	cases := []struct {
		id, host, first string
	}{
		{id: run + "-before-observe", host: "observe.test"},
		{id: run + "-before-enforce", host: "enforce.test"},
		{id: run + "-mid-observe", host: "observe.test", first: "hello"},
		{id: run + "-mid-enforce", host: "enforce.test", first: "hello"},
	}
	for _, c := range cases {
		hangUp(t, c.host, c.id, c.first)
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
			if len(gone) != 1 || gone[0].Error == "" {
				t.Errorf("%s: disconnect rows %+v, want one with an error", c.id, gone)
			} else {
				t.Logf("%s: the stream ended with %q", c.id, gone[0].Error)
			}
			continue
		}
		if done == nil || done.Status != 200 || done.Error != "" || done.ResponseBytes < len(c.first) {
			t.Errorf("%s: complete row %+v, want status 200, no error, the first piece's bytes", c.id, done)
		}
		if len(gone) > 0 {
			t.Logf("%s: the stream was reset (%q) after the complete row", c.id, gone[0].Error)
		}
	}

	// Object storage: each call's member, holding its call_end.
	s3c := s3Client(t)
	waitUntil(t, 2*time.Minute, "each call's raw member", func() bool {
		got := rawCallEnds(t, s3c)
		for _, c := range cases {
			status, ok := got[corr[c.id]]
			if want := int64(200); !ok || c.first != "" && status != want || c.first == "" && status != 0 {
				return false
			}
		}
		return true
	})
}
