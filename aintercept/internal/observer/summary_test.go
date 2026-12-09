package observer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/probe"
)

// The observers' stats summaries (docs/MCP.md, observer_stats and
// envoy_stats; #148, #170): every interval each observer writes its /stats
// document, its path probe's results and its own Envoy's allowlisted counters
// to the object store, <prefix>/observer-stats/<date>/<hour>/<mmss>-<pod>.json,
// so the API reads them without a path to the proxy pods. Never a token, a
// request's ids or Envoy's admin endpoint itself.

type puts struct {
	mu   sync.Mutex
	keys []string
	body map[string][]byte
}

func (p *puts) put(key string, b []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.body == nil {
		p.body = map[string][]byte{}
	}
	p.keys = append(p.keys, key)
	p.body[key] = b
	return nil
}

func (p *puts) snapshot() ([]string, map[string][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...), p.body
}

// fakeEnvoyAdmin serves /stats?format=json as Envoy does: counters and gauges
// as name/value, a histograms entry, and stats outside the allowlist. It
// records the query it was asked.
func fakeEnvoyAdmin(t *testing.T, query *string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stats" {
			http.NotFound(w, r)
			return
		}
		if query != nil {
			*query = r.URL.RawQuery
		}
		_, _ = w.Write([]byte(`{"stats":[
			{"name":"http.ingress_https.ext_proc.streams_started","value":12},
			{"name":"http.ingress_https.ext_proc.stream_msgs_sent","value":40},
			{"name":"cluster.upstream_anthropic.upstream_rq_2xx","value":9},
			{"name":"cluster.upstream_anthropic.upstream_cx_active","value":2},
			{"name":"http.ingress_https.downstream_rq_rx_reset","value":1},
			{"name":"server.version","value":1234},
			{"name":"cluster.upstream_anthropic.ssl.handshake","value":3},
			{"name":"listener.0.0.0.0_443.downstream_cx_total","value":5},
			{"name":"http.ingress_https.ext_proc.not_a_number","value":"text"},
			{"histograms":{"supported_quantiles":[0.5],"computed_quantiles":[]}}
		]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

var keyRE = regexp.MustCompile(`^p/observer-stats/\d{4}-\d{2}-\d{2}/\d{2}/\d{4}-pod-a\.json$`)

func TestStatsSummaryWrittenOnItsInterval(t *testing.T) {
	var p puts
	admin := fakeEnvoyAdmin(t, nil)
	stop := startStatsSummary(summaryConfig{
		Stats: func() any { return map[string]any{"accepted": 7} }, EnvoyAdmin: strings.TrimPrefix(admin.URL, "http://"),
		Pod: "pod-a", Prefix: "p", Every: 40 * time.Millisecond, Put: p.put,
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if keys, _ := p.snapshot(); len(keys) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fewer than three summaries in 5 s at a 40 ms interval")
		}
		time.Sleep(10 * time.Millisecond)
	}
	before, _ := p.snapshot()
	stop() // a last summary as the observer stops
	keys, bodies := p.snapshot()
	if len(keys) != len(before)+1 {
		t.Errorf("stop wrote %d summaries, want 1", len(keys)-len(before))
	}
	for _, k := range keys {
		if !keyRE.MatchString(k) {
			t.Errorf("key %q, want p/observer-stats/<date>/<hour>/<mmss>-pod-a.json", k)
		}
	}
	var s struct {
		Pod             string         `json:"pod"`
		At              string         `json:"at"`
		IntervalSeconds float64        `json:"interval_seconds"`
		Stats           map[string]any `json:"stats"`
		Envoy           struct {
			Stats map[string]float64 `json:"stats"`
		} `json:"envoy"`
	}
	if err := json.Unmarshal(bodies[keys[0]], &s); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, s.At)
	if s.Pod != "pod-a" || err != nil || at.Location() != time.UTC || s.Stats["accepted"] != float64(7) || s.IntervalSeconds != 0.04 {
		t.Errorf("summary %+v (%v)", s, err)
	}
	if !strings.Contains(keys[0], at.Format("2006-01-02/15/0405")) {
		t.Errorf("key %s isn't named by the summary's time %s", keys[0], s.At)
	}
	if s.Envoy.Stats["http.ingress_https.ext_proc.streams_started"] != 12 {
		t.Errorf("envoy %v", s.Envoy.Stats)
	}
}

// Deny by default: only ext_proc's counters, each cluster's upstream_rq_* and
// upstream_cx_*, and each listener's downstream_rq_* and downstream_cx_*
// (resets, timeouts: Envoy's response flags) are kept, whatever Envoy returns.
func TestStatsSummaryEnvoyAllowlist(t *testing.T) {
	var query string
	admin := fakeEnvoyAdmin(t, &query)
	b, err := buildSummary(summaryConfig{Stats: func() any { return nil }, EnvoyAdmin: strings.TrimPrefix(admin.URL, "http://"),
		Pod: "pod-a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Envoy struct {
			Stats map[string]float64 `json:"stats"`
			Error string             `json:"error"`
		} `json:"envoy"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"http.ingress_https.ext_proc.streams_started":   12,
		"http.ingress_https.ext_proc.stream_msgs_sent":  40,
		"cluster.upstream_anthropic.upstream_rq_2xx":    9,
		"cluster.upstream_anthropic.upstream_cx_active": 2,
		"http.ingress_https.downstream_rq_rx_reset":     1,
	}
	if len(s.Envoy.Stats) != len(want) || s.Envoy.Error != "" {
		t.Errorf("envoy stats %v (error %q), want %v", s.Envoy.Stats, s.Envoy.Error, want)
	}
	for k, v := range want {
		if s.Envoy.Stats[k] != v {
			t.Errorf("%s = %v, want %v", k, s.Envoy.Stats[k], v)
		}
	}
	if !strings.Contains(query, "format=json") || !strings.Contains(query, "usedonly") || !strings.Contains(query, "filter=") {
		t.Errorf("asked Envoy %q: want format=json, usedonly and the allowlist's filter", query)
	}

	// Envoy unreachable: the summary is still written, saying so.
	b, err = buildSummary(summaryConfig{Stats: func() any { return nil }, EnvoyAdmin: "127.0.0.1:1", Pod: "pod-a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.Envoy.Stats, s.Envoy.Error = nil, ""
	if err := json.Unmarshal(b, &s); err != nil || !strings.Contains(s.Envoy.Error, "connection refused") || len(s.Envoy.Stats) != 0 ||
		strings.Contains(s.Envoy.Error, "filter=") {
		t.Errorf("unreachable Envoy: %s", b)
	}
}

// The summary is /stats' document: the latest identity failures with their
// hint, client and route, never the token or the request's ids
// (TestLookupOutcomesByResolver); and no Interceptor endpoint.
func TestStatsSummaryCarriesNoTokenOrIDs(t *testing.T) {
	const token = "sk-ant-oat01-FAKEsummaryTOKENvalue000000000000000000000000000000"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer provider.Close()
	ids := identity.New(identity.Config{Lookup: true, Origin: provider.URL, Client: provider.Client(), RatePerSecond: 100, Burst: 100})
	ids.Begin("kh-1", "sk-ant…0001", "api.anthropic.com", map[string]string{
		"authorization": "Bearer " + token, "user-agent": "claude-code/2.1.330 (cli)",
		":path": "/v1/code/sessions/cse_FAKEsession/worker/heartbeat?x=1",
	}).Wait(2 * time.Second)
	ids.Begin("kh-2", "sk-ant…KEN0", "api.anthropic.com", map[string]string{
		"authorization": "Bearer sk-ant-si-FAKEworkerTOKEN01", ":path": "/v1/code/sessions/cse_FAKEother/x"})

	proc := events.NewProcessor(events.NewStdoutSink(discard{}), events.ProcessorConfig{})
	defer proc.Close()
	src := statsSource{proc: proc, budget: membudget.New(1 << 20), ids: ids}
	b, err := buildSummary(summaryConfig{Stats: src.doc, Pod: "pod-a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, "FAKEsummaryTOKEN", "FAKEworkerTOKEN", "cse_FAKE"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the summary holds %q: %s", secret, b)
		}
	}
	if !strings.Contains(string(b), "sk-ant…0001") || !strings.Contains(string(b), `"by_resolver"`) {
		t.Errorf("the summary lacks /stats' identity outcomes: %s", b)
	}
}

// Through the writer: the summary lands in the object store (here a local
// directory) at its key, like every other object the observer writes.
func TestStatsSummaryThroughTheWriter(t *testing.T) {
	dir := t.TempDir()
	target, err := events.NewDirTarget("local", dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := events.NewWriter(events.WriterConfig{SpoolDir: t.TempDir(), SkipFsync: true, FlushEvery: 20 * time.Millisecond,
		Targets: []events.Target{target}})
	if err != nil {
		t.Fatal(err)
	}
	stream := w.NewObjectStream(events.ObjectStreamConfig{Target: "local", ContentType: "application/json"})
	stop := startStatsSummary(summaryConfig{Stats: func() any { return map[string]any{"accepted": 1} },
		Probe: func() []probe.Result {
			return []probe.Result{{Host: "api.anthropic.com", Mode: "http", OK: true, Status: 404}}
		},
		Pod: "pod-a", Prefix: "p", Every: time.Hour, Put: stream.Put})
	stop()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var found []string
	_ = filepath.Walk(filepath.Join(dir, "p", "observer-stats"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 1 {
		t.Fatalf("summaries in the store: %v", found)
	}
	b, _ := os.ReadFile(found[0])
	var s struct {
		PathProbe []probe.Result `json:"path_probe"`
	}
	if err := json.Unmarshal(b, &s); err != nil || len(s.PathProbe) != 1 || s.PathProbe[0].Host != "api.anthropic.com" {
		t.Errorf("summary %s (%v)", b, err)
	}
}
