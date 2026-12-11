package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ── Override mode's own lookup budget (issue #150, item 1) ──────────────────

// A flood of credential-shaped tokens through an override alias uses up only
// the override partition's budget and evicts only its entries: transparent
// traffic's lookups still start, its cached owners stay, and /stats counts
// the override lookups that couldn't start.
func TestOverrideFloodLeavesTransparentAlone(t *testing.T) {
	p := newProvider(t)
	clk := &clock{t: time.Unix(1e9, 0)}
	c := New(Config{Lookup: true, Origin: p.URL, Client: p.Client(), Now: clk.now, MaxEntries: 100,
		Override: Budget{MaxInFlight: 2, RatePerSecond: 1, Burst: 3, MaxEntries: 4}})
	// A credential transparent traffic knows.
	c.Begin("kh-known", "sk-ant…0001", "api.anthropic.com", oauthHdrs).Wait(2 * time.Second)
	if _, ok := c.Get("kh-known"); !ok {
		t.Fatal("the known credential wasn't learned")
	}
	before := p.n.Load()

	p.status.Store(401) // the flood's tokens are refused
	started := 0
	for i := range 200 {
		tok := fmt.Sprintf("sk-ant-api03-FAKEflood%030d", i)
		if pend := c.BeginOverride(fmt.Sprintf("kh-flood-%d", i), "sk-ant…", "api.anthropic.com", map[string]string{"x-api-key": tok}); pend != nil {
			started++
			pend.Wait(2 * time.Second)
		}
	}
	if started > 3 {
		t.Errorf("the flood started %d lookups; the override burst is 3", started)
	}
	if n := p.n.Load() - before; n != int32(started) {
		t.Errorf("the provider saw %d lookups, want %d", n, started)
	}
	s := c.Stats()
	if s.Override.RateLimited != uint64(200-started) || s.Override.Entries > 4 {
		t.Errorf("override stats %+v; want %d rate-limited, at most 4 entries", s.Override, 200-started)
	}
	if s.Entries != 1 {
		t.Errorf("transparent entries %d, want 1 (the flood's are the override partition's)", s.Entries)
	}

	// Transparent traffic: its known owner stays, and its own budget is whole.
	if k, ok := c.Get("kh-known"); !ok || k.Email != "a@example.com" {
		t.Errorf("the known owner was evicted: %+v %v", k, ok)
	}
	p.status.Store(200)
	for i := range 3 {
		pend := c.Begin(fmt.Sprintf("kh-new-%d", i), "sk-ant…0002", "api.anthropic.com", oauthHdrs)
		if pend == nil {
			t.Fatalf("transparent lookup %d didn't start after the flood", i)
		}
		pend.Wait(2 * time.Second)
	}
	if n := c.Stats().Lookups["ratelimited"]; n != uint64(200-started) {
		t.Errorf("ratelimited %d; transparent lookups were limited too", n)
	}
}

// An override call's credential transparent traffic already has an answer,
// or a lookup, for isn't looked up again; an owner the override partition
// learns is known to both (the gate reads it, and so do the call's records).
func TestOverridePartitionSharesAnswers(t *testing.T) {
	p := newProvider(t)
	c := newCache(p, nil, nil)
	c.Begin("kh-1", "", "api.anthropic.com", oauthHdrs).Wait(2 * time.Second)
	if c.BeginOverride("kh-1", "", "api.anthropic.com", oauthHdrs) != nil || p.n.Load() != 1 {
		t.Errorf("a credential transparent traffic knows was looked up again (%d requests)", p.n.Load())
	}
	c.BeginOverride("kh-2", "", "api.anthropic.com", oauthHdrs).Wait(2 * time.Second)
	if k, ok := c.Get("kh-2"); !ok || k.Email != "a@example.com" {
		t.Errorf("the override partition's owner isn't known: %+v %v", k, ok)
	}
	if s := c.Stats(); s.Entries != 1 || s.Override.Entries != 1 {
		t.Errorf("entries %d, override %d; want 1 each", s.Entries, s.Override.Entries)
	}
}

// ── The ChatGPT workspace field (issue #150, item 2) ───────────────────────

// A ChatGPT workspace is named by its accounts/check entry's id: the id the
// request's chatgpt-account-id header and the token's chatgpt_account_id
// claim carry (confirmed on real captures). Another id beside it (the
// account's user's) neither names nor confirms a workspace.
func TestChatGPTWorkspaceIsTheID(t *testing.T) {
	ws := jwt(map[string]any{
		"https://api.openai.com/profile": map[string]any{"email": "dev@example.com"},
		"https://api.openai.com/auth":    map[string]any{"chatgpt_account_id": "ws-1"},
		"name":                           "Dev Example",
	})
	user := jwt(map[string]any{
		"https://api.openai.com/profile": map[string]any{"email": "dev@example.com"},
		"https://api.openai.com/auth":    map[string]any{"chatgpt_account_id": "user-1"},
		"name":                           "Dev Example",
	})
	body := `{"accounts":[{"id":"ws-1","account_id":"user-1","name":"Example Team"},{"id":"ws-2","account_id":"user-1"}]}`
	s := fake(t, "/backend-api/wham/accounts/check", "chatgpt-account-id", "ws-1", 0, body)
	o, err := (chatGPT{}).Lookup(t.Context(), s.Client(), s.URL, ws)
	if err != nil || o == nil || o.AccountID != "ws-1" || o.Org != "Example Team" || o.Memberships != "ws-1 ws-2" {
		t.Errorf("by id: %+v, %v; want ws-1 confirmed, memberships ws-1 ws-2", o, err)
	}
	s = fake(t, "/backend-api/wham/accounts/check", "chatgpt-account-id", "user-1", 0, body)
	if o, err := (chatGPT{}).Lookup(t.Context(), s.Client(), s.URL, user); err != nil || o != nil {
		t.Errorf("a claim naming account_id: %+v, %v; want nothing confirmed", o, err)
	}
	// The map shape: each key is the workspace's id, whatever its entry says.
	s = fake(t, "/backend-api/wham/accounts/check", "chatgpt-account-id", "ws-1", 0,
		`{"accounts":{"ws-1":{"account":{"account_id":"user-1","name":"Example Team"}}}}`)
	if o, err := (chatGPT{}).Lookup(t.Context(), s.Client(), s.URL, ws); err != nil || o == nil || o.Memberships != "ws-1" {
		t.Errorf("map shape: %+v, %v; want ws-1", o, err)
	}
}

// ── Cloud-session workers (issue #135) ──────────────────────────────────────

// Fake worker tokens and sessions: shaped like the real ones, never real.
const (
	workerTok = "sk-ant-si-FAKEworkerTOKENfortests00000001"
	sessionA  = "cse_FAKEsession000000000000A" // 24 after cse_, as every real one
)

// workerHdrs are a worker's call's headers, at path.
func workerHdrs(path string) map[string]string {
	return map[string]string{"authorization": "Bearer " + workerTok, ":path": path, "user-agent": "claude-code/2.1.335"}
}

// workerProvider answers the worker's GET of its session's worker with
// status, naming org in its anthropic-organization-id header ("": none).
func workerProvider(t *testing.T, status int, org string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/code/sessions/"+sessionA+"/worker" || r.Header.Get("Authorization") != "Bearer "+workerTok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if org != "" {
			w.Header().Set("anthropic-organization-id", org)
		}
		w.Header().Set("anthropic-workspace-id", "wrkspc_FAKE")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"worker":{"status":"FAKE"}}`))
	}))
	t.Cleanup(s.Close)
	return s, &n
}

// A worker's token is looked up at its session, from the request's own path:
// a 2xx naming the org in its header is its owner, org_only, type
// anthropic-worker; a refusal, any other status, or an answer without the
// header names no owner; on another host, nothing is asked and nothing
// recorded.
func TestWorkerLookup(t *testing.T) {
	path := "/v1/code/sessions/" + sessionA + "/worker/heartbeat"
	for _, tc := range []struct {
		name    string
		status  int
		org     string
		host    string
		want    outcome
		noOwner bool
	}{
		{"named", 200, "org-1", "api.anthropic.com", outcome{How: "lookup", Outcome: OutcomeOrgOnly, Type: "anthropic-worker",
			Provider: "anthropic", Host: "api.anthropic.com", Client: "claude-code/2.1.335", Next: 24 * time.Hour, OrgID: "org-1"}, false},
		{"refused", 401, "org-1", "api.anthropic.com", outcome{How: "lookup", Outcome: OutcomeRefused, Type: "anthropic-worker",
			Provider: "anthropic", Host: "api.anthropic.com", Client: "claude-code/2.1.335", HTTPStatus: 401, Attempts: 1, Next: time.Hour}, true},
		{"session gone", 404, "", "api.anthropic.com", outcome{How: "lookup", Outcome: OutcomeUnreachable, Type: "anthropic-worker",
			Provider: "anthropic", Host: "api.anthropic.com", Client: "claude-code/2.1.335", HTTPStatus: 404, Attempts: 1, Next: time.Minute}, true},
		{"no header", 200, "", "api.anthropic.com", outcome{How: "lookup", Outcome: OutcomeInvalid, Type: "anthropic-worker",
			Provider: "anthropic", Host: "api.anthropic.com", Client: "claude-code/2.1.335", Attempts: 1, Next: time.Hour}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, n := workerProvider(t, tc.status, tc.org)
			rec := &records{}
			clk := &clock{t: time.Unix(1e9, 0)}
			c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: rec.add, Now: clk.now})
			pend := c.Begin("kh-w", "sk-ant…0001", tc.host, workerHdrs(path))
			if pend == nil || !pend.Wait(2*time.Second) || n.Load() != 1 {
				t.Fatalf("no lookup, or it didn't end (%d requests)", n.Load())
			}
			c.Close()
			got := rec.all()
			if len(got) != 1 || stated(got[0]) != tc.want {
				t.Fatalf("records %+v\nwant %+v", got, tc.want)
			}
			k, ok := c.Get("kh-w")
			if tc.noOwner == ok {
				t.Errorf("owner %+v %v", k, ok)
			}
			if ok && (k.Person() || k.OrgID != tc.org) {
				t.Errorf("owner %+v: want org %s only", k, tc.org)
			}
		})
	}
	// Another host: not a provider's, so nothing is asked or recorded.
	s, n := workerProvider(t, 200, "org-1")
	rec := &records{}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: rec.add})
	if c.Begin("kh-w", "sk-ant…0001", "evil.example", workerHdrs(path)) != nil {
		t.Error("a lookup started for another host")
	}
	c.Close()
	if n.Load() != 0 || len(rec.all()) != 0 {
		t.Errorf("another host: %d requests, records %+v", n.Load(), rec.all())
	}
}

// A worker token on a path without a valid session id is never looked up: it
// stays no_lookup, type anthropic-worker, as before.
func TestWorkerWithoutASessionIsNoLookup(t *testing.T) {
	s, n := workerProvider(t, 200, "org-1")
	rec := &records{}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: rec.add})
	for i, p := range []string{"/v1/messages", "/v1/code/sessions/cse_short/worker", "/v1/code/sessions/" + sessionA + "/other"} {
		if c.Begin(fmt.Sprintf("kh-%d", i), "sk-ant…0001", "api.anthropic.com", workerHdrs(p)) != nil {
			t.Errorf("%s: a lookup started", p)
		}
	}
	c.Close()
	if n.Load() != 0 {
		t.Errorf("%d requests", n.Load())
	}
	for _, l := range rec.all() {
		if l.Outcome != OutcomeNoLookup || l.Type != "anthropic-worker" {
			t.Errorf("record %+v", stated(l))
		}
	}
}

// A later outcome that names a person replaces a worker's org-only owner (in
// the cache; in the credentials table, newest success wins: flush's tests).
func TestWorkerOwnerReplacedByAPerson(t *testing.T) {
	s, _ := workerProvider(t, 200, "org-1")
	rec := &records{}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: rec.add})
	c.Begin("kh-w", "sk-ant…0001", "api.anthropic.com", workerHdrs("/v1/code/sessions/"+sessionA+"/worker")).Wait(2 * time.Second)
	if k, ok := c.Get("kh-w"); !ok || k.Person() || k.OrgID != "org-1" {
		t.Fatalf("worker owner %+v %v", k, ok)
	}
	c.Observe(observedProfile("kh-w"))
	if k, ok := c.Get("kh-w"); !ok || k.AccountID != "acc-1" || k.How != "observed" {
		t.Errorf("after a person was named: %+v %v", k, ok)
	}
	c.Close()
	got := rec.all()
	if len(got) != 2 || got[0].Outcome != OutcomeOrgOnly || got[1].Outcome != OutcomePerson {
		t.Errorf("records %+v", got)
	}
}

// The worker's token never appears in a record, a log, /stats or an error,
// whatever the lookup's outcome.
func TestWorkerTokenNeverLeaks(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	var out bytes.Buffer
	for _, tc := range []struct {
		status int
		org    string
	}{{200, "org-1"}, {200, ""}, {401, ""}, {403, ""}, {404, ""}, {500, ""}} {
		s, _ := workerProvider(t, tc.status, tc.org)
		c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: func(l Learned) { _ = json.NewEncoder(&out).Encode(l) }})
		for i, p := range []string{"/v1/code/sessions/" + sessionA + "/worker/heartbeat", "/v1/code/sessions/cse_bad/worker"} {
			c.Begin(fmt.Sprintf("kh-%d", i), "sk-ant…0001", "api.anthropic.com", workerHdrs(p)).Wait(2 * time.Second)
		}
		c.Close()
		_ = json.NewEncoder(&out).Encode(c.Stats())
		if _, err := (anthropicWorker{}).LookupScoped(t.Context(), s.Client(), s.URL, workerTok, sessionA); err != nil {
			out.WriteString(err.Error())
		}
	}
	if _, err := (anthropicWorker{}).LookupScoped(t.Context(), http.DefaultClient, "http://127.0.0.1:1", workerTok, sessionA); err != nil {
		out.WriteString(err.Error())
	}
	for name, s := range map[string]string{"logs": logs.String(), "records, stats and errors": out.String()} {
		if strings.Contains(s, workerTok) || strings.Contains(s, "FAKEworker") {
			t.Errorf("the token is in the %s: %s", name, s)
		}
	}
	if !strings.Contains(logs.String(), "unauthorized") {
		t.Errorf("the failures weren't logged: %s", logs.String())
	}
}

// The worker's lookup target is the one template, at the fixed host: only a
// valid session id from the request's path reaches its URL; nothing else from
// the client (its Host, :authority, X-Forwarded-Host, the rest of its path,
// its query, its other headers) does, and the scheme, host and port never
// change. An invalid id makes no request at all.
func TestWorkerLookupTargetIsFixed(t *testing.T) {
	type sent struct {
		url string
		hdr http.Header
	}
	var reqs []sent
	tr := roundTripper(func(r *http.Request) (*http.Response, error) {
		reqs = append(reqs, sent{r.URL.String(), r.Header.Clone()})
		return &http.Response{StatusCode: 401, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
	})
	c := New(Config{Lookup: true, Client: &http.Client{Transport: tr}})
	hostile := func(path string) map[string]string {
		h := workerHdrs(path)
		for k, v := range map[string]string{":authority": "evil.example", "host": "evil.example:8443", "x-forwarded-host": "evil.example",
			":scheme": "http", "cookie": "sessionKey=sk-ant-sid01-FAKEcookie0000000001", "anthropic-beta": "evil", "x-api-key": ""} {
			h[k] = v
		}
		return h
	}
	for i, p := range []string{
		"/v1/code/sessions/" + sessionA + "/worker",
		"/v1/code/sessions/" + sessionA + "/worker/heartbeat",
		"/v1/code/sessions/" + sessionA + "/worker/events/stream?from_sequence_num=1&next=https://evil.example/x#frag",
	} {
		reqs = nil
		c.Begin(fmt.Sprintf("kh-ok-%d", i), "sk-ant…0001", "api.anthropic.com", hostile(p)).Wait(time.Second)
		if len(reqs) != 1 || reqs[0].url != "https://api.anthropic.com/v1/code/sessions/"+sessionA+"/worker" {
			t.Fatalf("%s: asked %v", p, reqs)
		}
		u, _ := url.Parse(reqs[0].url)
		if u.Scheme != "https" || u.Host != "api.anthropic.com" || u.Port() != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			t.Errorf("%s: target %s", p, reqs[0].url)
		}
		var names []string
		for k := range reqs[0].hdr {
			names = append(names, k)
		}
		slices.Sort(names)
		if want := []string{"Accept", "Anthropic-Version", "Authorization", "User-Agent"}; !slices.Equal(names, want) ||
			reqs[0].hdr.Get("Authorization") != "Bearer "+workerTok || reqs[0].hdr.Get("User-Agent") != userAgent {
			t.Errorf("%s: sent headers %v; want only %v, the client's none", p, reqs[0].hdr, want)
		}
	}
	for i, p := range []string{
		"/v1/code/sessions/cse_short/worker",
		"/v1/code/sessions/" + sessionA + "B/worker",                  // 25: longer than any seen
		"/v1/code/sessions/" + sessionA[:len(sessionA)-1] + "/worker", // 23
		"/v1/code/sessions/" + sessionA[:len(sessionA)-2] + ".A/worker",
		"/v1/code/sessions/" + sessionA[:len(sessionA)-3] + "%2F/worker",
		"/v1/code/sessions/" + sessionA[:len(sessionA)-2] + "-A/worker",
		"/v1/code/sessions/" + sessionA[:len(sessionA)-2] + "\u00e9/worker",
		"/v1/code/sessions/../" + sessionA + "/worker",
		"/v1/code/sessions/" + sessionA + "@evil.example/worker",
		"/v1/code/sessions/" + sessionA,
		"/v1/code/sessions/" + sessionA + "/workers",
		"/v1/code/sessions/" + sessionA + "/x/worker",
		"/v1/code/sessions//" + sessionA + "/worker",
		"https://evil.example/v1/code/sessions/" + sessionA + "/worker",
		"/V1/code/sessions/" + sessionA + "/worker",
		"/v1/code/sessions/env_FAKEsession0000000000A/worker",
		"",
	} {
		reqs = nil
		if c.Begin(fmt.Sprintf("kh-bad-%d", i), "sk-ant…0001", "api.anthropic.com", hostile(p)) != nil || len(reqs) != 0 {
			t.Errorf("%q: a lookup started: %v", p, reqs)
		}
	}
	// LookupScoped itself refuses an id that isn't one.
	reqs = nil
	if _, err := (anthropicWorker{}).LookupScoped(context.Background(), &http.Client{Transport: tr}, "https://api.anthropic.com", workerTok, "cse_x/../../v1/me"); err == nil || len(reqs) != 0 {
		t.Errorf("an invalid id: %v, asked %v", err, reqs)
	}
	// The worker resolver takes only the worker's token, as a bearer, on api.anthropic.com.
	for _, h := range []map[string]string{
		{"x-api-key": workerTok, ":path": "/v1/code/sessions/" + sessionA + "/worker"},
		{"authorization": "Bearer " + oauthTok, ":path": "/v1/code/sessions/" + sessionA + "/worker"},
	} {
		if _, ok := (anthropicWorker{}).Credential("api.anthropic.com", h); ok {
			t.Errorf("took %v", h)
		}
	}
	if _, ok := (anthropicWorker{}).Credential("claude.ai", workerHdrs("/v1/code/sessions/"+sessionA+"/worker")); ok {
		t.Error("took a worker token on claude.ai")
	}
}

// ── A failed lookup never replaces a known owner ────────────────────────────

// An owner learned from the call's own response (observed) while its lookup
// was in flight survives that lookup's failure: a negative answer fills only
// an empty slot or replaces another negative one, in either partition.
func TestFailedLookupKeepsAnObservedOwner(t *testing.T) {
	for _, status := range []int{401, 403, 503} {
		for _, override := range []bool{false, true} {
			p := newProvider(t)
			p.status.Store(int32(status))
			p.release = make(chan struct{})
			rec := &records{}
			c := New(Config{Lookup: true, Origin: p.URL, Client: p.Client(), Learned: rec.add})
			begin := c.Begin
			if override {
				begin = c.BeginOverride
			}
			pend := begin("kh-1", "sk-ant…0001", "api.anthropic.com", oauthHdrs)
			if pend == nil {
				t.Fatal("no lookup")
			}
			c.Observe(observedProfile("kh-1"))
			close(p.release)
			pend.Wait(2 * time.Second)
			c.Close()
			if k, ok := c.Get("kh-1"); !ok || k.AccountID != "acc-1" || k.How != "observed" {
				t.Errorf("status %d, override %v: owner after the failed lookup %+v %v; want the observed one", status, override, k, ok)
			}
			// The failure is still recorded, as the newest attempt.
			if got := rec.all(); len(got) != 2 || got[0].Outcome != OutcomePerson || got[1].Outcome == OutcomePerson {
				t.Errorf("status %d, override %v: records %+v", status, override, got)
			}
		}
	}
}
