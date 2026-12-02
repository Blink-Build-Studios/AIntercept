package identity

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// records is a Learned callback that keeps what it's given.
type records struct {
	mu  sync.Mutex
	got []Learned
}

func (r *records) add(l Learned) { r.mu.Lock(); r.got = append(r.got, l); r.mu.Unlock() }
func (r *records) all() []Learned {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Learned(nil), r.got...)
}

// The parts of a record a test states: what was asked, how it ended, and the
// owner (on success only).
type outcome struct {
	How, Outcome, Type, Provider, Host, Client string
	HTTPStatus, Attempts                       int
	Next                                       time.Duration // after the record's time
	AccountID, OrgID, Org                      string
}

func stated(l Learned) outcome {
	return outcome{How: l.How, Outcome: l.Outcome, Type: l.Type, Provider: l.Provider, Host: l.Host, Client: l.Client,
		HTTPStatus: l.HTTPStatus, Attempts: l.Attempts, Next: time.Duration(l.NextNS - l.NS),
		AccountID: l.AccountID, OrgID: l.OrgID, Org: l.Org}
}

// Every lookup's outcome is recorded (handoff §11U), not only an owner: what
// was asked (the resolver, provider, host and client), how it ended (the
// outcome, its status, the attempts so far, when it's tried again), and the
// owner on success. Never the token.
func TestEveryOutcomeIsRecorded(t *testing.T) {
	oauth := map[string]string{"authorization": "Bearer " + oauthTok, "user-agent": "claude-cli/2.1.308 (external, sdk-cli)", ":path": "/v1/messages"}
	key := map[string]string{"x-api-key": apiKey, "user-agent": "anthropic-sdk-python/0.40.1"}
	profile := func(status int, body string, hdrs ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i+1 < len(hdrs); i += 2 {
				w.Header().Set(hdrs[i], hdrs[i+1])
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	const day, hour, minute = 24 * time.Hour, time.Hour, time.Minute
	cases := []struct {
		name  string
		hdrs  map[string]string
		serve http.HandlerFunc
		want  outcome
	}{
		{"person", oauth, profile(200, profileBody),
			outcome{How: "lookup", Outcome: "person", Type: "anthropic-oauth", Next: day, AccountID: "acc-1", OrgID: "org-1", Org: "Example Co"}},
		{"org only: an API key without the directory", key, profile(200, `{"id":"org-9","type":"organization","name":"Key Org"}`),
			outcome{How: "lookup", Outcome: "org_only", Type: "anthropic-key", Next: day, OrgID: "org-9", Org: "Key Org"}},
		{"org only: an inference-only token", oauth, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/claude_code/policy_limits" {
				w.Header().Set("anthropic-organization-id", "org-2")
				_, _ = w.Write([]byte(`{}`))
				return
			}
			w.WriteHeader(403)
		}, outcome{How: "lookup", Outcome: "org_only", Type: "anthropic-oauth-inference", Next: day, OrgID: "org-2"}},
		{"refused: rejected (401)", oauth, profile(401, ""),
			outcome{How: "lookup", Outcome: "refused", Type: "anthropic-oauth", HTTPStatus: 401, Attempts: 1, Next: hour}},
		{"refused: forbidden (403)", oauth, profile(403, ""),
			outcome{How: "lookup", Outcome: "refused", Type: "anthropic-oauth", HTTPStatus: 403, Attempts: 1, Next: hour}},
		{"challenged", oauth, profile(403, "", "cf-mitigated", "challenge"),
			outcome{How: "lookup", Outcome: "challenged", Type: "anthropic-oauth", HTTPStatus: 403, Attempts: 1, Next: hour}},
		{"invalid: a shape it doesn't know", oauth, profile(200, `{"unexpected":true}`),
			outcome{How: "lookup", Outcome: "invalid", Type: "anthropic-oauth", Attempts: 1, Next: hour}},
		{"unreachable: a 5xx", oauth, profile(503, ""),
			outcome{How: "lookup", Outcome: "unreachable", Type: "anthropic-oauth", HTTPStatus: 503, Attempts: 1, Next: minute}},
		{"unreachable: a timeout", oauth, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}, outcome{How: "lookup", Outcome: "unreachable", Type: "anthropic-oauth", Attempts: 1, Next: minute}},
	}
	var all []Learned
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := httptest.NewServer(c.serve)
			defer s.Close()
			clk := &clock{t: time.Unix(1e9, 0)}
			rec := &records{}
			cache := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Timeout: 100 * time.Millisecond, Now: clk.now, Learned: rec.add})
			if p := cache.Begin("kh-1", "sk-ant…0001", "api.anthropic.com:443", c.hdrs); p == nil || !p.Wait(3*time.Second) {
				t.Fatal("no lookup, or it didn't end")
			}
			got := rec.all()
			if len(got) != 1 {
				t.Fatalf("%d records, want 1: %+v", len(got), got)
			}
			l := got[0]
			want := c.want
			want.Provider, want.Host = "anthropic", "api.anthropic.com"
			want.Client = strings.SplitN(c.hdrs["user-agent"], " ", 2)[0]
			if stated(l) != want {
				t.Errorf("record\n got %+v\nwant %+v", stated(l), want)
			}
			if l.KeyHash != "kh-1" || l.KeyHint != "sk-ant…0001" || l.NS != clk.now().UnixNano() {
				t.Errorf("record names %q %q at %d", l.KeyHash, l.KeyHint, l.NS)
			}
			if want.Outcome != "person" && (l.Email != "" || l.Name != "") {
				t.Errorf("a %s record names a person: %+v", want.Outcome, l)
			}
			all = append(all, got...)
		})
	}
	b, _ := json.Marshal(all)
	if strings.Contains(string(b), oauthTok) || strings.Contains(string(b), apiKey) || strings.Contains(string(b), "FAKE") {
		t.Errorf("a record holds the token: %s", b)
	}
}

// A credential no lookup is made for is recorded once per pod per
// NegativeTTL, never once per call, in each case: no resolver takes it,
// lookups are off, or its provider isn't looked up. Its type comes from the
// resolver that would take it, else the token's kind. A credential on a host
// no provider serves isn't recorded.
func TestNoLookupOncePerNegativeTTL(t *testing.T) {
	worker := map[string]string{"authorization": "Bearer sk-ant-si-FAKEworkerTOKEN01", "user-agent": "claude-code/2.1.330 (cli)"}
	oauth := map[string]string{"authorization": "Bearer " + oauthTok, "user-agent": "claude-cli/2.1.308 (external, cli)"}
	gemini := map[string]string{"x-goog-api-key": "AIzaFAKEgeminiKEY"}
	cases := []struct {
		name           string
		cfg            Config
		host           string
		hdrs           map[string]string
		typ, provider  string
		client         string
		recordExpected bool
	}{
		{"no resolver takes it: a cloud-session worker", Config{Lookup: true}, "api.anthropic.com", worker, "anthropic-worker", "anthropic", "claude-code/2.1.330", true},
		{"no resolver takes it: another kind", Config{Lookup: true}, "generativelanguage.googleapis.com", gemini, "other", "google", "", true},
		{"lookups are off", Config{Lookup: false}, "api.anthropic.com", oauth, "anthropic-oauth", "anthropic", "claude-cli/2.1.308", true},
		{"its provider isn't looked up", Config{Lookup: true, Providers: []string{"openai"}}, "api.anthropic.com", oauth, "anthropic-oauth", "anthropic", "claude-cli/2.1.308", true},
		{"a host no provider serves", Config{Lookup: true}, "example.com", oauth, "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clk := &clock{t: time.Unix(1e9, 0)}
			rec := &records{}
			cfg := c.cfg
			cfg.Now, cfg.Learned = clk.now, rec.add
			cache := New(cfg)
			for range 3 {
				if cache.Begin("kh-n", "sk-ant…KEN0", c.host, c.hdrs) != nil {
					t.Fatal("a lookup started")
				}
			}
			clk.add(59 * time.Minute)
			cache.Begin("kh-n", "sk-ant…KEN0", c.host, c.hdrs)
			got := rec.all()
			if !c.recordExpected {
				if len(got) != 0 {
					t.Fatalf("records %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("%d records within the negative TTL, want 1: %+v", len(got), got)
			}
			want := outcome{Outcome: "no_lookup", Type: c.typ, Provider: c.provider, Host: c.host, Client: c.client, Next: time.Hour}
			if stated(got[0]) != want {
				t.Errorf("record\n got %+v\nwant %+v", stated(got[0]), want)
			}
			clk.add(2 * time.Minute)
			cache.Begin("kh-n", "sk-ant…KEN0", c.host, c.hdrs)
			if n := len(rec.all()); n != 2 {
				t.Errorf("%d records after the negative TTL, want 2", n)
			}
			if _, ok := cache.Get("kh-n"); ok {
				t.Error("a credential no lookup was made for is known")
			}
			b, _ := json.Marshal(rec.all())
			if strings.Contains(string(b), "FAKE") {
				t.Errorf("a record holds the token: %s", b)
			}
		})
	}
}

// A lookup the rate limit (or MaxInFlight) skips isn't an outcome: nothing is
// recorded, and the credential's next call tries again.
func TestRateLimitedLookupRecordsNothing(t *testing.T) {
	p := newProvider(t)
	p.release = make(chan struct{})
	rec := &records{}
	c := New(Config{Lookup: true, Origin: p.URL, Client: p.Client(), MaxInFlight: 1, Learned: rec.add})
	a := c.Begin("kh-a", "", "api.anthropic.com", oauthHdrs)
	if c.Begin("kh-b", "", "api.anthropic.com", oauthHdrs) != nil {
		t.Fatal("a second lookup started past MaxInFlight 1")
	}
	close(p.release)
	a.Wait(2 * time.Second)
	if got := rec.all(); len(got) != 1 || got[0].KeyHash != "kh-a" {
		t.Errorf("records %+v, want kh-a's only", got)
	}
	if b := c.Begin("kh-b", "", "api.anthropic.com", oauthHdrs); b == nil || !b.Wait(2*time.Second) {
		t.Error("the skipped credential wasn't looked up on its next call")
	}
}

// attempts counts a credential's failed lookups in a row, and a success
// resets it.
func TestAttemptsCountAndReset(t *testing.T) {
	p := newProvider(t)
	clk := &clock{t: time.Unix(1e9, 0)}
	rec := &records{}
	c := newCache(p, clk, rec.add)
	lookup := func() Learned {
		t.Helper()
		n := len(rec.all())
		if pend := c.Begin("kh-1", "", "api.anthropic.com", oauthHdrs); pend == nil || !pend.Wait(2*time.Second) {
			t.Fatal("no lookup")
		}
		got := rec.all()
		if len(got) != n+1 {
			t.Fatalf("%d records, want %d", len(got), n+1)
		}
		return got[n]
	}
	p.status.Store(503)
	var attempts []int
	for range 3 {
		attempts = append(attempts, lookup().Attempts)
		clk.add(61 * time.Second)
	}
	p.status.Store(200)
	if l := lookup(); l.Outcome != "person" || l.Attempts != 0 {
		t.Errorf("success: %s, %d attempts", l.Outcome, l.Attempts)
	}
	clk.add(25 * time.Hour)
	p.status.Store(401)
	attempts = append(attempts, lookup().Attempts)
	if want := []int{1, 2, 3, 1}; !equalInts(attempts, want) {
		t.Errorf("attempts %v, want %v", attempts, want)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// An observed owner is recorded as a person, with where it was seen.
func TestObservedOwnerIsAPerson(t *testing.T) {
	rec := &records{}
	clk := &clock{t: time.Unix(1e9, 0)}
	c := New(Config{Learned: rec.add, Now: clk.now})
	c.Observe(observedProfile("kh-1"))
	got := rec.all()
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	want := outcome{How: "observed", Outcome: "person", Type: "anthropic-oauth", Provider: "anthropic", Host: "api.anthropic.com",
		Client: "claude-cli/2.1.308", Next: 24 * time.Hour, AccountID: "acc-1", OrgID: "org-1"}
	if stated(got[0]) != want {
		t.Errorf("record\n got %+v\nwant %+v", stated(got[0]), want)
	}
}

// observedProfile is the client's own profile response to a call with credential kh.
func observedProfile(kh string) *events.Event {
	return &events.Event{Host: "api.anthropic.com", Path: "/api/oauth/profile", Status: 200, KeyHash: kh, KeyHint: "sk-ant…0001",
		Client: map[string]string{"user-agent": "claude-cli/2.1.308 (external, cli)"},
		Auth:   &events.AuthIdentity{AccountID: "acc-1", Email: "a@example.com", Name: "Ada", OrgID: "org-1"}}
}

// An OpenAI service-account key (`sk-svcacct-…`) belongs to a service, not a
// person (handoff §11V.8): no lookup is made, and its no_lookup record says
// it's a service account, from the provider and the key here (the UI never
// parses the hint). Any other OpenAI key is looked up.
func TestServiceAccountKeyIsNoLookup(t *testing.T) {
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked++; w.WriteHeader(401) }))
	defer s.Close()
	rec := &records{}
	clk := &clock{t: time.Unix(1e9, 0)}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Now: clk.now, Learned: rec.add})
	svc := map[string]string{"authorization": "Bearer sk-svcacct-FAKEserviceKEY0001", "user-agent": "openai-node/4.73.0"}
	if c.Begin("kh-svc", "sk-svcacct…0001", "api.openai.com", svc) != nil || asked != 0 {
		t.Fatalf("a service-account key was looked up (%d requests)", asked)
	}
	got := rec.all()
	if len(got) != 1 || !got[0].ServiceAccount {
		t.Fatalf("records %+v, want one service account", got)
	}
	want := outcome{Outcome: "no_lookup", Type: "openai-key", Provider: "openai", Host: "api.openai.com", Client: "openai-node/4.73.0", Next: time.Hour}
	if stated(got[0]) != want {
		t.Errorf("record\n got %+v\nwant %+v", stated(got[0]), want)
	}
	user := map[string]string{"authorization": "Bearer " + openaiKey}
	if p := c.Begin("kh-user", "sk-proj…0001", "api.openai.com", user); p == nil || !p.Wait(2*time.Second) {
		t.Fatal("a project key wasn't looked up")
	}
	if got := rec.all(); len(got) != 2 || got[1].ServiceAccount {
		t.Errorf("records %+v: a project key isn't a service account", got)
	}
}
