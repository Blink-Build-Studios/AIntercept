package probe

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// proxyStub stands in for Envoy: a TLS server answering for any SNI.
func proxyStub(t *testing.T, h http.HandlerFunc) (*Prober, func()) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &Prober{
		Target:          strings.TrimPrefix(srv.URL, "https://"),
		Roots:           roots,
		MinLeafValidity: time.Minute,
		Timeout:         5 * time.Second,
	}, srv.Close
}

// httptest's certificate is valid for "example.com".
const host = "example.com"

func TestCheckProviderAnswer(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.WriteHeader(http.StatusUnauthorized)
	})
	defer done()
	r := p.Check(context.Background(), host, "")
	if !r.OK || r.Status != 401 {
		t.Fatalf("want OK with status 401, got %+v", r)
	}
	if r.LeafNotAfter.IsZero() {
		t.Fatal("want the served leaf's expiry recorded")
	}
}

func TestCheckEnvoyLocalReplyFails(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Server"] = nil
		http.Error(w, "upstream connect error or disconnect/reset before headers", http.StatusServiceUnavailable)
	})
	defer done()
	if r := p.Check(context.Background(), host, ""); r.OK || !strings.Contains(r.Error, "wasn't reached") {
		t.Fatalf("want upstream failure, got %+v", r)
	}
}

func TestCheckEnvoyLocal404Fails(t *testing.T) {
	// Envoy's own 404 (no route for the host) also has no server header.
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Server"] = nil
		w.WriteHeader(http.StatusNotFound)
	})
	defer done()
	if r := p.Check(context.Background(), host, ""); r.OK || !strings.Contains(r.Error, "wasn't reached") {
		t.Fatalf("want an Envoy-local 404 to fail, got %+v", r)
	}
}

func TestCheckUntrustedCertFails(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {})
	defer done()
	p.Roots = x509.NewCertPool()
	if r := p.Check(context.Background(), host, ""); r.OK {
		t.Fatalf("want TLS failure against an unrelated root, got %+v", r)
	}
}

func TestCheckLeafNearExpiryFails(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "x")
	})
	defer done()
	p.MinLeafValidity = 1000000 * time.Hour
	if r := p.Check(context.Background(), host, ""); r.OK || !strings.Contains(r.Error, "renewal") {
		t.Fatalf("want leaf-validity failure, got %+v", r)
	}
}

func TestMonitorServesVerdict(t *testing.T) {
	status := http.StatusUnauthorized
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) {
		if status >= 500 {
			w.Header()["Server"] = nil
		} else {
			w.Header().Set("Server", "x")
		}
		w.WriteHeader(status)
	})
	defer done()
	m := &Monitor{Prober: p, Targets: []Target{{Host: host}}, Interval: time.Hour}

	get := func() int {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/path", nil))
		return rec.Code
	}
	if got := get(); got != http.StatusServiceUnavailable {
		t.Fatalf("before the first round: want 503, got %d", got)
	}
	m.round(context.Background())
	if got := get(); got != http.StatusOK {
		t.Fatalf("healthy path: want 200, got %d", got)
	}
	status = http.StatusServiceUnavailable
	m.round(context.Background())
	if got := get(); got != http.StatusServiceUnavailable {
		t.Fatalf("Envoy local reply: want 503, got %d", got)
	}
}

func TestProbeSendsMarker(t *testing.T) {
	var got string
	p, done := proxyStub(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(MarkerHeader)
		w.Header().Set("Server", "x")
	})
	defer done()
	p.Marker = Marker("salt")
	p.Check(context.Background(), host, "")
	if got == "" || got != Marker("salt") {
		t.Fatalf("probe request carried marker %q, want %q", got, Marker("salt"))
	}
	if Marker("salt") == Marker("other") {
		t.Fatal("marker must depend on the salt")
	}
}

func TestParseTargets(t *testing.T) {
	got := ParseTargets(
		[]string{"api.anthropic.com", "claude.ai", "*.oaiusercontent.com", "*.other.com", "new.example.com", "opted.example.com", "*.wild.example.org", "*.picked.example.org"},
		[]string{"claude.ai=claude.ai/cdn-cgi/trace", "*.oaiusercontent.com=sdmntprcentralus.oaiusercontent.com/",
			"opted.example.com=opted.example.com/health", "*.picked.example.org=a.picked.example.org/"},
		[]string{"new.example.com", "opted.example.com", "*.wild.example.org", "*.picked.example.org"},
	)
	want := []Target{
		{Entry: "api.anthropic.com", Host: "api.anthropic.com", Path: "/"},
		{Entry: "claude.ai", Host: "claude.ai", Path: "/cdn-cgi/trace"},
		{Entry: "*.oaiusercontent.com", Host: "sdmntprcentralus.oaiusercontent.com", Path: "/"},
		// A host the catch-all serves: the handshake only, unless a target
		// opts it in to the HTTP request (a wildcard needs one to be probed).
		{Entry: "new.example.com", Host: "new.example.com", TLSOnly: true},
		{Entry: "opted.example.com", Host: "opted.example.com", Path: "/health"},
		{Entry: "*.picked.example.org", Host: "a.picked.example.org", Path: "/"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("target %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

// A TLS-only probe (a host the catch-all serves, with no target) passes or
// fails on the handshake through the proxy and the served leaf alone: it
// sends no HTTP request.
func TestCheckTLSOnly(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a TLS-only probe sent %s %s", r.Method, r.URL.Path)
	})
	defer done()
	tlsOnly := Target{Entry: host, Host: host, TLSOnly: true}
	if r := p.Probe(context.Background(), tlsOnly); !r.OK || r.Mode != ModeTLS || r.Status != 0 || r.LeafNotAfter.IsZero() {
		t.Fatalf("want a passing TLS-only probe with the leaf's expiry, got %+v", r)
	}
	p.MinLeafValidity = 1000000 * time.Hour
	if r := p.Probe(context.Background(), tlsOnly); r.OK || !strings.Contains(r.Error, "renewal") {
		t.Fatalf("want leaf-validity failure, got %+v", r)
	}
	p.MinLeafValidity = time.Minute
	p.Roots = x509.NewCertPool()
	if r := p.Probe(context.Background(), tlsOnly); r.OK || !strings.Contains(r.Error, "TLS handshake") {
		t.Fatalf("want a handshake failure against an unrelated root, got %+v", r)
	}
}

// With a target, a catch-all host gets the HTTP request, as a dedicated one.
func TestCheckHTTPMode(t *testing.T) {
	var path string
	p, done := proxyStub(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Server", "x")
	})
	defer done()
	if r := p.Probe(context.Background(), Target{Entry: host, Host: host, Path: "/health"}); !r.OK || r.Mode != ModeHTTP || path != "/health" {
		t.Fatalf("want an HTTP probe of /health, got %+v (requested %q)", r, path)
	}
}

// /healthz/path says how each host was probed.
func TestMonitorReportsMode(t *testing.T) {
	p, done := proxyStub(t, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Server", "x") })
	defer done()
	m := &Monitor{Prober: p, Targets: []Target{{Entry: "a", Host: host, Path: "/"}, {Entry: "b", Host: host, TLSOnly: true}}, Interval: time.Hour}
	m.round(context.Background())
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/path", nil))
	var body struct {
		Hosts []Result `json:"hosts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Hosts) != 2 || body.Hosts[0].Mode != ModeHTTP || body.Hosts[1].Mode != ModeTLS || !strings.Contains(rec.Body.String(), `"mode":"tls"`) {
		t.Fatalf("modes not reported: %s", rec.Body.String())
	}
}
