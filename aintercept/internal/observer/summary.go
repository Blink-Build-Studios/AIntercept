package observer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/probe"
)

// The stats summary (docs/MCP.md, observer_stats and envoy_stats): every
// interval (OBSERVER_STATS_SUMMARY_SECONDS, default 60; 0 off) the observer
// writes its /stats document, its path probe's latest results and its own
// Envoy's allowlisted counters to the object store, at
// <prefix>/observer-stats/<YYYY-MM-DD>/<HH>/<MMSS>-<pod>.json, named by the
// summary's time. The API reads the newest per pod from there: it never
// reaches the proxy pods, and Envoy's admin endpoint is only ever read here,
// inside the pod, on localhost. The bucket's lifecycle expires them with the
// schema samples. Nothing in it is content, a token or a request's ids: /stats
// keeps only what's safe to show (identity's hints, clients and routes), and
// the Interceptor's endpoint is left out.

// envoyStatAllow is which of Envoy's stats a summary keeps, deny by default:
// the ext_proc filters' counters (the observer's streams and messages), each
// cluster's upstream_rq_* and upstream_cx_* (status classes, timeouts,
// resets, connect failures, overflow), and each HTTP listener's
// downstream_rq_* and downstream_cx_* (status classes, resets, timeouts:
// Envoy's response flags, as counters). Envoy is asked for these only
// (envoyStatFilter), and the answer is checked again here.
var envoyStatAllow = regexp.MustCompile(`^(http\.[a-z0-9_]+\.ext_proc\.|cluster\.[a-z0-9_]+\.upstream_(rq|cx)_|http\.[a-z0-9_]+\.downstream_(rq|cx)_)[a-z0-9_.]+$`)

const envoyStatFilter = `^(http\.[a-z0-9_]+\.ext_proc\.|cluster\.[a-z0-9_]+\.upstream_(rq|cx)_|http\.[a-z0-9_]+\.downstream_(rq|cx)_)`

// maxEnvoyStats bounds the stats one summary carries (about 70 a cluster).
const maxEnvoyStats = 4000

type summaryConfig struct {
	// Stats is the /stats document (statsSource.doc).
	Stats func() any
	// Probe is the path probe's latest results (nil: no path probe).
	Probe func() []probe.Result
	// EnvoyAdmin is this pod's Envoy admin address, host:port on localhost
	// ("" : no Envoy).
	EnvoyAdmin string
	Pod        string
	Prefix     string
	Every      time.Duration
	// Put writes one object (an events.ObjectStream's Put).
	Put func(key string, body []byte) error
}

// StatsKey is where a pod's summary at `at` goes.
func StatsKey(prefix, pod string, at time.Time) string {
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	return fmt.Sprintf("%sobserver-stats/%s-%s.json", p, at.UTC().Format("2006-01-02/15/0405"), pod)
}

// startStatsSummary writes a summary every cfg.Every until the returned stop,
// which writes a last one.
func startStatsSummary(cfg summaryConfig) func() {
	write := func() {
		at := time.Now()
		b, err := buildSummary(cfg, at)
		if err == nil {
			err = cfg.Put(StatsKey(cfg.Prefix, cfg.Pod, at), b)
		}
		if err != nil {
			slog.Warn("stats summary not written", "err", err)
		}
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(cfg.Every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				write()
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		write()
	}
}

// buildSummary is one summary at `at`, as JSON.
func buildSummary(cfg summaryConfig, at time.Time) ([]byte, error) {
	stats, err := json.Marshal(cfg.Stats())
	if err != nil {
		return nil, err
	}
	// The Interceptor's endpoint is configuration (the config view says
	// whether one is set), not a counter.
	var doc map[string]any
	if json.Unmarshal(stats, &doc) == nil {
		if ic, ok := doc["interceptor"].(map[string]any); ok {
			delete(ic, "endpoint")
		}
	}
	out := map[string]any{
		"pod":              cfg.Pod,
		"at":               at.UTC().Format(time.RFC3339),
		"interval_seconds": cfg.Every.Seconds(),
		"stats":            doc,
	}
	if cfg.Probe != nil {
		out["path_probe"] = cfg.Probe()
	}
	if cfg.EnvoyAdmin != "" {
		envoy := map[string]any{}
		s, truncated, err := envoyStats(cfg.EnvoyAdmin)
		if err != nil {
			envoy["error"] = err.Error()
		} else {
			envoy["stats"] = s
			if truncated {
				envoy["truncated"] = true
			}
		}
		out["envoy"] = envoy
	}
	return json.Marshal(out)
}

var envoyClient = &http.Client{Timeout: 3 * time.Second}

// envoyStats reads the allowlisted stats from Envoy's admin endpoint (this
// pod's, on localhost): counters and gauges by name. truncated says
// maxEnvoyStats cut them.
func envoyStats(admin string) (map[string]float64, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u := "http://" + admin + "/stats?format=json&usedonly&filter=" + url.QueryEscape(envoyStatFilter)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := envoyClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the cause, without the URL
		}
		return nil, false, fmt.Errorf("envoy admin: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("envoy admin: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Stats []json.RawMessage `json:"stats"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&body); err != nil {
		return nil, false, fmt.Errorf("envoy admin: %w", err)
	}
	out := map[string]float64{}
	truncated := false
	for _, raw := range body.Stats {
		var s struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		}
		if json.Unmarshal(raw, &s) != nil || !envoyStatAllow.MatchString(s.Name) {
			continue
		}
		v, ok := s.Value.(float64)
		if !ok {
			continue
		}
		if len(out) >= maxEnvoyStats {
			truncated = true
			break
		}
		out[s.Name] = v
	}
	return out, truncated, nil
}
