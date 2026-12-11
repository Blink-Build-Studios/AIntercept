//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// upgradeRefused asks host for a WebSocket at path, tagged id, and returns
// the answer, which must not be a 101.
func upgradeRefused(t *testing.T, host, path, id string) (int, string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", envoyAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	_, _ = io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"x-e2e-id: "+id+"\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "+base64.StdEncoding.EncodeToString(nonce[:])+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("%s %s%s: %v", id, host, path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusSwitchingProtocols {
		t.Fatalf("%s: upgraded; want it refused", id)
	}
	return resp.StatusCode, string(body)
}

// A refused WebSocket upgrade is recorded as an ordinary call (#156): the
// upstream's refusal with no body (the case that was lost) and with one,
// through the observing and the enforcing filter, and Envoy's own answer when
// the upstream can't be reached, which says so in the call's error. Each has
// its response headers and its complete row, and its call's raw member
// (call_end with the status) in object storage.
func TestRefusedUpgradeRecorded(t *testing.T) {
	run := tag(t)
	cases := []struct {
		id, host, path string
		status         int
		body           string
		err            string // a substring of the call's error; "": none
	}{
		{id: run + "-empty", host: "observe.test", path: "/ws/refuse?status=400", status: 400},
		{id: run + "-body", host: "observe.test", path: "/ws/refuse?status=403&body=no-dictation-here", status: 403, body: "no-dictation-here"},
		{id: run + "-enforce", host: "enforce.test", path: "/ws/refuse?status=400", status: 400},
		{id: run + "-envoy", host: "unreachable.test", path: "/ws", status: 503, err: "upstream_reset_before_response_started"},
	}
	for _, c := range cases {
		status, body := upgradeRefused(t, c.host, c.path, c.id)
		if status != c.status || (c.body != "" && body != c.body) {
			t.Fatalf("%s: %d %q, want %d %q", c.id, status, body, c.status, c.body)
		}
	}

	// The observer's rows: the response headers and one complete row each.
	corr := map[string]string{} // x-e2e-id -> correlation id
	var evs []events.Event
	waitUntil(t, 30*time.Second, "a complete row for each refused upgrade", func() bool {
		evs = readEvents(t)
		for _, e := range evs {
			if id := e.Headers["x-e2e-id"]; e.Phase == events.PhaseRequestHeaders && strings.HasPrefix(id, run) {
				corr[id] = e.CorrelationID
			}
		}
		for _, c := range cases {
			if completeOf(evs, corr[c.id]) == nil {
				return false
			}
		}
		return true
	})
	for _, c := range cases {
		id := corr[c.id]
		var headers *events.Event
		for i := range evs {
			if evs[i].CorrelationID == id && evs[i].Phase == events.PhaseResponseHeaders {
				headers = &evs[i]
			}
		}
		if headers == nil || headers.Status != c.status || len(headers.Headers) == 0 {
			t.Errorf("%s: response headers row %+v", c.id, headers)
		}
		e := completeOf(evs, id)
		if e.Status != c.status || e.ResponseBytes != len(c.body) && c.body != "" {
			t.Errorf("%s: complete status %d, %d response bytes; want %d, %d", c.id, e.Status, e.ResponseBytes, c.status, len(c.body))
		}
		if c.err == "" && e.Error != "" || c.err != "" && !strings.Contains(e.Error, c.err) {
			t.Errorf("%s: error %q, want %q", c.id, e.Error, c.err)
		}
	}

	// Object storage: each call's member, holding its call_end and its status.
	s3c := s3Client(t)
	waitUntil(t, 2*time.Minute, "each refused upgrade's raw member", func() bool {
		got := rawCallEnds(t, s3c)
		for _, c := range cases {
			if got[corr[c.id]] != int64(c.status) {
				return false
			}
		}
		return true
	})
}

// completeOf is a call's complete row (nil: none yet).
func completeOf(evs []events.Event, corr string) *events.Event {
	for i := range evs {
		if e := &evs[i]; corr != "" && e.CorrelationID == corr && e.Phase == events.PhaseComplete && e.Transport == "" {
			return e
		}
	}
	return nil
}

// rawCallEnds is the status of each call with a member in the raw files (a
// call_end record and its rows).
func rawCallEnds(t *testing.T, c *s3.Client) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for id, r := range rawCalls(t, c) {
		out[id] = r.Status
	}
	return out
}

// rawCalls is the call_end record's call of each call with a member in the
// raw files.
func rawCalls(t *testing.T, c *s3.Client) map[string]canon.Request {
	t.Helper()
	out := map[string]canon.Request{}
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(context.Background())
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, o := range page.Contents {
			if !strings.Contains(*o.Key, "/raw/") || !strings.HasSuffix(*o.Key, ".ndjson.gz") {
				continue
			}
			obj, err := c.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: o.Key})
			if err != nil {
				t.Fatalf("get %s: %v", *o.Key, err)
			}
			var b bytes.Buffer
			_, _ = b.ReadFrom(obj.Body)
			obj.Body.Close()
			recs, ranges, err := records.ReadRawFile(b.Bytes())
			if err != nil {
				t.Fatalf("%s: %v", *o.Key, err)
			}
			member := map[string]bool{}
			for _, r := range ranges {
				member[r.CallID] = true
			}
			for _, r := range recs {
				if r.Kind == records.KindCallEnd && r.Call != nil && member[r.CallID] {
					out[r.CallID] = *r.Call
				}
			}
		}
	}
	return out
}
