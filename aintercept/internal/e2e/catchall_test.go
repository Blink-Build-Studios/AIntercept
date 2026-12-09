//go:build e2e

// End-to-end test of the catch-all (docs/PROVIDERS.md, "Adding a domain
// without code") through a real Envoy running the chart's own config:
// scripts/test-interceptor.sh renders it with test hosts added to
// interception.allowlist and starts it with certsvc, an observer and TLS
// upstreams (test/interceptor/compose.yml). Nothing in the Envoy template
// names these hosts.
package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/wsframe"
)

var (
	catchallEnvoy  = envOr("E2E_CATCHALL_ENVOY", "localhost:10443")
	catchallRoot   = envOr("E2E_CATCHALL_ROOT", "../../../test/interceptor/out/catchall/ca/root-ca.crt")
	catchallEvents = envOr("E2E_CATCHALL_EVENTS", "../../../test/interceptor/out/events-catchall.ndjson")
	catchallHealth = envOr("E2E_CATCHALL_HEALTH", "http://localhost:19011/healthz/path")
)

// fixtureMarker is in every answer from the fixture's "/" (fixture/cmd/fixture).
const fixtureMarker = "SYNTHETIC-FIXTURE-MARKER-7f3a9c"

// catchallTLS is a client TLS config for SNI sni, trusting the interception
// root (insecure: accept any certificate, for a host no leaf covers).
func catchallTLS(t *testing.T, sni string, insecure bool, alpn ...string) *tls.Config {
	t.Helper()
	pemBytes, err := os.ReadFile(catchallRoot)
	if err != nil {
		t.Fatalf("interception root: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		t.Fatal("no certificate in the interception root")
	}
	return &tls.Config{ServerName: sni, RootCAs: roots, InsecureSkipVerify: insecure, NextProtos: alpn} //nolint:gosec // insecure only where a test asks
}

// catchallGet sends GET https://<host><path> through the catch-all Envoy over
// a TLS connection whose SNI is sni, over HTTP/2.
func catchallGet(t *testing.T, sni, host, path string, insecure bool) (*http.Response, string) {
	t.Helper()
	cfg := catchallTLS(t, sni, insecure, "h2", "http/1.1")
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   cfg,
		DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&tls.Dialer{Config: cfg}).DialContext(ctx, network, catchallEnvoy)
		},
	}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "https://"+host+path, nil)
	resp, err := (&http.Client{Transport: tr, Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s%s (SNI %s): %v", host, path, sni, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// tag is a unique path segment, so a test finds its own call's record.
func tag(t *testing.T) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return strings.ToLower(t.Name()) + "-" + base64.RawURLEncoding.EncodeToString(b[:])
}

// waitObserved waits for the catch-all observer's record of a call to host
// whose path starts with path.
func waitObserved(t *testing.T, host, path string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range readEventsFrom(catchallEvents) {
			if e.Host == host && strings.HasPrefix(e.Path, path) {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("the observer has no record of %s%s", host, path)
}

// A host that's only in interception.allowlist is intercepted (certsvc's leaf,
// verified against the interception root), observed, and forwarded to its
// upstream over HTTP/2; and a wildcard entry's host, one label under it.
func TestCatchallInterceptsANewHost(t *testing.T) {
	for _, host := range []string{"new.example.test", "a.wild.example.test"} {
		path := "/" + tag(t)
		resp, body := catchallGet(t, host, host, path, false)
		if resp.StatusCode != 200 || !strings.Contains(body, fixtureMarker) {
			t.Fatalf("%s: status %d: %s", host, resp.StatusCode, body)
		}
		if resp.ProtoMajor != 2 || !strings.Contains(body, `"proto":"HTTP/2.0"`) {
			t.Errorf("%s: client %s, upstream %s; want HTTP/2 on both hops", host, resp.Proto, body)
		}
		waitObserved(t, host, path)
	}
}

// SSE streams through the catch-all.
func TestCatchallSSE(t *testing.T) {
	resp, body := catchallGet(t, "new.example.test", "new.example.test", "/stream", false)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") ||
		strings.Count(body, "event: chunk") != 5 || !strings.Contains(body, "event: done") {
		t.Fatalf("status %d, %s: %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
}

// :authority must be the connection's SNI: a request for another allowlisted
// host on this connection gets 421 Misdirected Request, as does a host two
// labels under a wildcard entry (its SNI matches Envoy's filter chain, but the
// entry covers one label).
func TestCatchallMisdirected(t *testing.T) {
	for _, c := range []struct{ sni, host string }{
		{"new.example.test", "a.wild.example.test"},
		{"a.wild.example.test", "new.example.test"},
		{"x.y.wild.example.test", "x.y.wild.example.test"},
	} {
		resp, body := catchallGet(t, c.sni, c.host, "/", true)
		if resp.StatusCode != http.StatusMisdirectedRequest || strings.Contains(body, fixtureMarker) {
			t.Errorf("SNI %s, :authority %s: status %d, want 421: %s", c.sni, c.host, resp.StatusCode, body)
		}
	}
}

// :authority with the default port ("host:443", as Cursor's HTTP/2 client
// sends it) is the same host: routed and observed, not 404 or 421. Another port
// is another origin: never answered for by the host's upstream.
func TestCatchallAuthorityWithPort(t *testing.T) {
	path := "/" + tag(t)
	resp, body := catchallGet(t, "new.example.test", "new.example.test:443", path, false)
	if resp.StatusCode != 200 || !strings.Contains(body, fixtureMarker) {
		t.Fatalf(":443: status %d: %s", resp.StatusCode, body)
	}
	waitObserved(t, "new.example.test", path)
	resp, body = catchallGet(t, "new.example.test", "new.example.test:8443", "/", false)
	if resp.StatusCode != http.StatusNotFound || strings.Contains(body, fixtureMarker) {
		t.Errorf(":8443: status %d, want 404: %s", resp.StatusCode, body)
	}
}

// A server name outside the allowlist is not intercepted: no TLS handshake.
func TestCatchallNotAllowlisted(t *testing.T) {
	c, err := tls.Dial("tcp", catchallEnvoy, catchallTLS(t, "other.example.test", true))
	if err == nil {
		c.Close()
		t.Fatal("Envoy completed a TLS handshake for a host outside the allowlist")
	}
}

// An upstream whose certificate isn't trusted, or doesn't name the host, fails
// the request (503); it's never forwarded unverified.
func TestCatchallVerifiesUpstream(t *testing.T) {
	for _, host := range []string{"untrusted.example.test", "wrongname.example.test"} {
		resp, body := catchallGet(t, host, host, "/", false)
		if resp.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, fixtureMarker) {
			t.Errorf("%s: status %d, want 503: %s", host, resp.StatusCode, body)
		}
	}
}

// gRPC (HTTP/2, trailers) through the catch-all, observed.
func TestCatchallGRPC(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///"+catchallEnvoy,
		grpc.WithTransportCredentials(credentials.NewTLS(catchallTLS(t, "new.example.test", false))),
		grpc.WithAuthority("new.example.test"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("gRPC call: %v", err)
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Errorf("status %v, want SERVING", resp.GetStatus())
	}
	waitObserved(t, "new.example.test", "/grpc.health.v1.Health/Check")
}

// A WebSocket upgrade through the catch-all (HTTP/1.1 upstream), observed.
func TestCatchallWebSocket(t *testing.T) {
	c, err := tls.Dial("tcp", catchallEnvoy, catchallTLS(t, "new.example.test", false, "http/1.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	_, _ = io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: new.example.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "+base64.StdEncoding.EncodeToString(nonce[:])+"\r\n\r\n")
	r := bufio.NewReader(c)
	if status, _ := r.ReadString('\n'); !strings.Contains(status, "101") {
		t.Fatalf("upgrade: %q", status)
	}
	for {
		l, err := r.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	_, _ = c.Write(wsframe.Encode(wsframe.OpText, []byte("hello"), true))
	if op, msg := wsRead(t, r); op != wsframe.OpText || msg != "echo: hello (silly clown)" {
		t.Errorf("reply %d %q", op, msg)
	}
	_, _ = c.Write(wsframe.Encode(wsframe.OpClose, nil, true))
	waitObserved(t, "new.example.test", "/ws")
}

// The path probe, on hosts the catch-all serves: TLS-only without a target
// (it passes on the handshake and leaf alone, even for an upstream that would
// fail a request), the HTTP request with one (which fails for a bad upstream).
// /healthz/path says which.
func TestCatchallPathProbe(t *testing.T) {
	want := map[string]struct {
		mode string
		ok   bool
	}{
		"new.example.test":       {"tls", true},
		"untrusted.example.test": {"tls", true},
		"a.wild.example.test":    {"http", true},
		"wrongname.example.test": {"http", false},
	}
	deadline := time.Now().Add(30 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		resp, err := http.Get(catchallHealth)
		if err == nil {
			var body struct {
				Hosts []struct {
					Host, Mode string
					OK         bool
				} `json:"hosts"`
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			last = string(b)
			if json.Unmarshal(b, &body) == nil && len(body.Hosts) == len(want) {
				bad := false
				for _, h := range body.Hosts {
					if w, ok := want[h.Host]; !ok || w.mode != h.Mode || w.ok != h.OK {
						bad = true
					}
				}
				if !bad {
					return
				}
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("/healthz/path never showed %v; last: %s", want, last)
}

var catchallStore = envOr("E2E_CATCHALL_STORE", "../../../test/interceptor/out/catchall-store")

// The stats summary (docs/MCP.md, observer_stats and envoy_stats) through the
// chart's own Envoy config: the observer reads its pod's Envoy admin endpoint
// on localhost and writes /stats, the path probe and the allowlisted Envoy
// counters to the store under observer-stats/; only ext_proc's, the clusters'
// upstream_rq_*/upstream_cx_* and the listeners' downstream_rq_*/_cx_* stats.
func TestCatchallStatsSummary(t *testing.T) {
	resp, _ := catchallGet(t, "new.example.test", "new.example.test", "/"+tag(t), false)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	allowed := regexp.MustCompile(`^(http\.[a-z0-9_]+\.ext_proc\.|cluster\.[a-z0-9_]+\.upstream_(rq|cx)_|http\.[a-z0-9_]+\.downstream_(rq|cx)_)`)
	deadline := time.Now().Add(30 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		var newest string
		_ = filepath.Walk(filepath.Join(catchallStore, "observer-stats"), func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && p > newest {
				newest = p
			}
			return nil
		})
		if newest != "" {
			b, _ := os.ReadFile(newest)
			last = string(b)
			var s struct {
				Pod   string         `json:"pod"`
				Stats map[string]any `json:"stats"`
				Envoy struct {
					Stats map[string]float64 `json:"stats"`
					Error string             `json:"error"`
				} `json:"envoy"`
				PathProbe []map[string]any `json:"path_probe"`
			}
			if json.Unmarshal(b, &s) == nil && s.Envoy.Stats["http.ingress_https.ext_proc.streams_started"] > 0 &&
				s.Envoy.Stats["cluster.upstream_dynamic.upstream_rq_total"] > 0 && len(s.PathProbe) > 0 && s.Stats != nil {
				for name := range s.Envoy.Stats {
					if !allowed.MatchString(name) {
						t.Errorf("a stat outside the allowlist: %s", name)
					}
				}
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("no stats summary with Envoy's ext_proc and upstream counters in %s; last: %.2000s", catchallStore, last)
}
