//go:build e2e

// Hardening against untrusted request fields, through a real Envoy: enforce's
// hold deadline and early 413 (Envoy arms no message timeout in
// FULL_DUPLEX_STREAMED), and the caps on what the observer records.
package e2e

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// holdTimeout is the e2e observer's INTERCEPTOR_HOLD_TIMEOUT_SECONDS
// (test/interceptor/compose.yml).
const holdTimeout = 3 * time.Second

// rawRequest writes head (and body) on a new connection to Envoy and returns
// the connection and a reader for its response.
func rawRequest(t *testing.T, head, body string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.DialTimeout("tcp", envoyAddr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial Envoy: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := c.Write([]byte(head + body)); err != nil {
		t.Fatalf("write: %v", err)
	}
	return c, bufio.NewReader(c)
}

// A client that starts an upload to an enforced path and never finishes it
// is refused at the hold deadline (onError: deny, the default): its request
// isn't held for as long as the client likes.
func TestEnforceSlowUploadRefusedAtTheHoldDeadline(t *testing.T) {
	head := "POST /v1/messages HTTP/1.1\r\nHost: enforce.test\r\nContent-Type: application/json\r\n" +
		"Transfer-Encoding: chunked\r\n\r\n"
	first := `{"model":"fixture-model","messages":[`
	start := time.Now()
	c, r := rawRequest(t, head, fmt.Sprintf("%x\r\n%s\r\n", len(first), first)) // and then nothing more
	_ = c.SetReadDeadline(time.Now().Add(holdTimeout + 10*time.Second))
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatalf("no response to a stalled upload within the hold deadline + 10 s: %v", err)
	}
	took := time.Since(start)
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status %d, want 408", resp.StatusCode)
	}
	if took < holdTimeout-500*time.Millisecond {
		t.Fatalf("refused after %v, before the %v deadline", took, holdTimeout)
	}
}

// A Content-Length over the enforce cap (32 MiB) gets its 413 at the headers:
// the client hasn't sent the body, and nothing of it is held.
func TestEnforceOversizedContentLengthRefusedAtOnce(t *testing.T) {
	head := "POST /v1/messages HTTP/1.1\r\nHost: enforce.test\r\nContent-Type: application/json\r\n" +
		fmt.Sprintf("Content-Length: %d\r\n\r\n", 32<<20+1)
	c, r := rawRequest(t, head, `{"model":"fixture-model"`) // a few bytes of the 32 MiB it claims
	_ = c.SetReadDeadline(time.Now().Add(holdTimeout - time.Second))
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatalf("no response before the hold deadline: %v", err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", resp.StatusCode)
	}
}

// A small gzip body that decodes to a huge tool name and thousands of tools
// is recorded with the tool list capped (events.DefaultLimits), and the
// observer stays up.
func TestCompressedToolListCappedAtTheObserver(t *testing.T) {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	prefix := "e2e_bomb_" + hex.EncodeToString(id) + "_"
	var b strings.Builder
	b.WriteString(`{"model":"fixture-model","messages":[],"tools":[{"name":"` + prefix + strings.Repeat("x", 4<<20) + `"}`)
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, `,{"name":"%s%05d"}`, prefix, i)
	}
	b.WriteString(`]}`)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(b.String()))
	_ = w.Close()
	if gz.Len() > 512<<10 {
		t.Fatalf("the body should be small on the wire: %d bytes", gz.Len())
	}
	req, _ := http.NewRequest("POST", "http://"+envoyAddr+"/v1/messages", bytes.NewReader(gz.Bytes()))
	req.Host = "observe.test"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	resp.Body.Close()

	lim := events.DefaultLimits
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range readEvents(t) {
			if e.Phase != events.PhaseComplete || len(e.ToolsAvailable) == 0 || !strings.HasPrefix(e.ToolsAvailable[0].Name, prefix) {
				continue
			}
			if n := len(e.ToolsAvailable); n > lim.Tools {
				t.Fatalf("%d tools recorded; cap %d", n, lim.Tools)
			}
			total := 0
			for _, tr := range e.ToolsAvailable {
				if len(tr.Name) > lim.ToolNameBytes {
					t.Fatalf("a %d-byte tool name recorded; cap %d", len(tr.Name), lim.ToolNameBytes)
				}
				total += len(tr.Name)
			}
			if total > lim.ToolListBytes {
				t.Fatalf("tool list of %d bytes recorded; cap %d", total, lim.ToolListBytes)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("the call was never recorded with its tools")
}
