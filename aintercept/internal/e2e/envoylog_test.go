//go:build e2e

// End-to-end test of Envoy's id for each request and its access log to the
// object store (docs/MCP.md, envoy_log and trace_call), through a real Envoy
// running the chart's own config on both of its listeners: the transparent
// one (the catch-all stack) and the override one (the override stack). The
// upstream (the fixture's /headers) says what it received.
//
// What it proves:
//   - the upstream receives exactly the headers the client sent, with or
//     without a client's own x-request-id: Envoy's id never reaches it;
//   - the access-log line the observer wrote to the store and the call it
//     recorded carry the same id, and the line keeps a client's x-request-id
//     as it came;
//   - the line holds the access log's fields only, its path without the
//     query string.
package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

var overrideStore = envOr("E2E_OVERRIDE_STORE", "../../../test/interceptor/out/override-store")

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// The access-log line's fields as stored (the observer's allowlist).
var envoyLogFields = []string{"authority", "bytes_received", "bytes_sent", "downstream_remote_address", "duration_ms",
	"envoy_id", "listener", "method", "path", "pod", "protocol", "response_flags", "start_time", "status",
	"upstream_host", "upstream_service_time", "user_agent", "x_forwarded_for", "x_request_id"}

// exactClient sends GET http(s)://<host><path> with exactly hdr (Go adds
// nothing: the user agent is set, compression off), over HTTP/2 (h2) or
// HTTP/1.1, through dial.
func exactClient(t *testing.T, scheme, host, path string, h2 bool, hdr map[string]string,
	dial func(ctx context.Context, network, addr string) (net.Conn, error), tlsCfg *tls.Config) (int, string, string) {
	t.Helper()
	tr := &http.Transport{DisableCompression: true, ForceAttemptHTTP2: h2, TLSClientConfig: tlsCfg}
	if scheme == "https" {
		tr.DialTLSContext = dial
	} else {
		tr.DialContext = dial
	}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{} // HTTP/1.1 only
	}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", scheme+"://"+host+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s%s: %v", host, path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, resp.Proto, string(b)
}

// envoyLogLines reads every access-log line under store's envoy-log/.
func envoyLogLines(t *testing.T, store string) []map[string]any {
	t.Helper()
	var out []map[string]any
	_ = filepath.Walk(filepath.Join(store, "envoy-log"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".ndjson.gz") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Errorf("%s: %v", p, err)
			return nil
		}
		raw, _ := io.ReadAll(zr)
		for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) == nil {
				out = append(out, m)
			}
		}
		return nil
	})
	return out
}

// callEnds reads the call_end records in store's raw files, by call id.
func callEnds(t *testing.T, store string) map[string]records.Record {
	t.Helper()
	out := map[string]records.Record{}
	_ = filepath.Walk(filepath.Join(store, "raw"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".ndjson.gz") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		recs, _, err := records.ReadRawFile(b)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			return nil
		}
		for _, r := range recs {
			if r.Kind == records.KindCallEnd && r.Call != nil {
				out[r.CallID] = r
			}
		}
		return nil
	})
	return out
}

type listenerCase struct {
	// logged: the :authority Envoy logs, after the override listener's
	// rewrite to the alias's upstream (as its stdout line has it).
	name, scheme, host, logged, listener, store, events string
	h2                                                  bool
	dial                                                func(ctx context.Context, network, addr string) (net.Conn, error)
	tls                                                 *tls.Config
}

func listenerCases(t *testing.T) []listenerCase {
	tlsCfg := catchallTLS(t, "new.example.test", false, "h2", "http/1.1")
	tlsDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&tls.Dialer{Config: tlsCfg}).DialContext(ctx, network, catchallEnvoy)
	}
	tlsCfg1 := catchallTLS(t, "new.example.test", false, "http/1.1")
	tlsDial1 := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&tls.Dialer{Config: tlsCfg1}).DialContext(ctx, network, catchallEnvoy)
	}
	plainDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, overrideAddr)
	}
	return []listenerCase{
		{"transparent/h2", "https", "new.example.test", "new.example.test", "ingress_https", catchallStore, catchallEvents, true, tlsDial, tlsCfg},
		{"transparent/http1", "https", "new.example.test", "new.example.test", "ingress_https", catchallStore, catchallEvents, false, tlsDial1, tlsCfg1},
		{"override/http1", "http", newAlias, "new.example.test", "ingress_override", overrideStore, overrideEvents, false, plainDial, nil},
	}
}

func TestEnvoyIDNeverReachesTheUpstream(t *testing.T) {
	for _, lc := range listenerCases(t) {
		for _, clientRID := range []string{"", "client-rid-" + tag(t)} {
			name := lc.name + "/without-x-request-id"
			if clientRID != "" {
				name = lc.name + "/with-x-request-id"
			}
			t.Run(name, func(t *testing.T) {
				id := tag(t)
				path := "/headers/" + id
				sent := map[string]string{"user-agent": "e2e-envoy-id/1.0", "x-e2e-tag": id, "accept": "application/json"}
				if clientRID != "" {
					sent["x-request-id"] = clientRID
				}
				status, proto, body := exactClient(t, lc.scheme, lc.host, path+"?key=e2e-not-a-secret", lc.h2, sent, lc.dial, lc.tls)
				if status != 200 {
					t.Fatalf("status %d: %s", status, body)
				}
				if wantProto := map[bool]string{true: "HTTP/2.0", false: "HTTP/1.1"}[lc.h2]; proto != wantProto {
					t.Errorf("client spoke %s, want %s", proto, wantProto)
				}
				saw := sawOf(t, body)
				// Exactly what the client sent: no header added, removed or changed.
				if !mapsEqual(saw.Headers, sent) {
					t.Errorf("the upstream received %v\nthe client sent     %v", saw.Headers, sent)
				}

				// The access-log line, in the store, with Envoy's id.
				var line map[string]any
				deadline := time.Now().Add(30 * time.Second)
				for time.Now().Before(deadline) && line == nil {
					for _, l := range envoyLogLines(t, lc.store) {
						if l["path"] == path {
							if line != nil {
								t.Fatalf("two lines for %s", path)
							}
							line = l
						}
					}
					if line == nil {
						time.Sleep(time.Second)
					}
				}
				if line == nil {
					t.Fatalf("no access-log line for %s under %s/envoy-log", path, lc.store)
				}
				var keys []string
				for k := range line {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				if !slices.Equal(keys, envoyLogFields) {
					t.Errorf("line fields %v, want %v", keys, envoyLogFields)
				}
				envoyID, _ := line["envoy_id"].(string)
				if !uuidRE.MatchString(envoyID) {
					t.Fatalf("envoy id %q isn't a UUID: %v", envoyID, line)
				}
				if envoyID == clientRID || strings.Contains(body, envoyID) {
					t.Errorf("Envoy's id %s reached the upstream (%s)", envoyID, body)
				}
				if line["x_request_id"] != clientRID {
					t.Errorf("x_request_id %v, want the client's %q", line["x_request_id"], clientRID)
				}
				for k, want := range map[string]any{"listener": lc.listener, "authority": lc.logged, "status": 200.0,
					"method": "GET", "user_agent": "e2e-envoy-id/1.0"} {
					if line[k] != want {
						t.Errorf("line %s = %v, want %v", k, line[k], want)
					}
				}
				if raw, _ := json.Marshal(line); strings.Contains(string(raw), "e2e-not-a-secret") {
					t.Errorf("the line carries the query string: %s", raw)
				}

				// The call the observer recorded carries the same id: its rows and its record.
				var call *events.Event
				for time.Now().Before(deadline.Add(15*time.Second)) && call == nil {
					for _, e := range readEventsFrom(lc.events) {
						if e.Phase == events.PhaseComplete && strings.HasPrefix(e.Path, path+"?") { // its query redacted
							e := e
							call = &e
						}
					}
					if call == nil {
						time.Sleep(500 * time.Millisecond)
					}
				}
				if call == nil {
					t.Fatalf("the observer has no complete row for %s", path)
				}
				if call.EnvoyID != envoyID {
					t.Errorf("the call's envoy id %q, the line's %q", call.EnvoyID, envoyID)
				}
				var rec records.Record
				for time.Now().Before(deadline.Add(30*time.Second)) && rec.Call == nil {
					rec = callEnds(t, lc.store)[call.CorrelationID]
					if rec.Call == nil {
						time.Sleep(time.Second)
					}
				}
				if rec.Call == nil {
					t.Fatalf("no call_end record for %s in %s/raw", call.CorrelationID, lc.store)
				}
				if rec.Call.EnvoyID != envoyID || !strings.HasPrefix(rec.Call.Trail, "H!@0 h200@") || !strings.Contains(rec.Call.Trail, " C@") {
					t.Errorf("call_end envoy id %q trail %q; want %q and a GET's trail", rec.Call.EnvoyID, rec.Call.Trail, envoyID)
				}
			})
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}
