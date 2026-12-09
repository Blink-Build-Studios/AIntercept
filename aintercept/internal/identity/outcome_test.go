package identity

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

// today is the resolvers before issue #159: no catch-all for the sk-ant-
// kinds without a resolver of their own. A credential of such a kind whose
// lookup fails must be recorded exactly as these record it.
func today() []Resolver {
	var rs []Resolver
	for _, r := range Resolvers(nil) {
		if _, ok := r.(anthropicOther); !ok {
			rs = append(rs, r)
		}
	}
	return rs
}

// Any sk-ant- credential sent to api.anthropic.com is looked up (issue #159):
// /v1/organizations/me, with the credential as x-api-key. One the provider
// answers names its organization (org_only; its type stays other, its
// token kind says what it is), which the Interceptor's identity and the org
// gate then see.
func TestOtherAnthropicKindIsLookedUp(t *testing.T) {
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.Header.Get("x-api-key") != otherTok || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"id":"org-9","type":"organization","name":"Key Org"}`))
	}))
	defer s.Close()
	clk := &clock{t: time.Unix(1e9, 0)}
	rec := &records{}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Now: clk.now, Learned: rec.add})
	hdrs := map[string]string{"x-api-key": otherTok, "user-agent": "anthropic-sdk-python/0.40.1", ":path": "/v1/messages"}
	if p := c.Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs); p == nil || !p.Wait(2*time.Second) {
		t.Fatal("no lookup, or it didn't end")
	}
	if len(asked) != 1 || asked[0] != "/v1/organizations/me" {
		t.Errorf("asked %v", asked)
	}
	got := rec.all()
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	want := outcome{How: "lookup", Outcome: "org_only", Type: "other", Provider: "anthropic", Host: "api.anthropic.com",
		Client: "anthropic-sdk-python/0.40.1", Next: 24 * time.Hour, OrgID: "org-9", Org: "Key Org"}
	if stated(got[0]) != want || got[0].TokenKind != "sk-ant-admin01" {
		t.Errorf("record\n got %+v %q\nwant %+v sk-ant-admin01", stated(got[0]), got[0].TokenKind, want)
	}
	if id := c.Resolve(Call{KeyHash: "kh-o"}); id.OrgID != "org-9" || id.Source != SourceNone {
		t.Errorf("identity %+v: want the org, no person", id)
	}
	if r := c.Stats().ByResolver["anthropic-other"]; r["ok"] != 1 || r["org_only"] != 1 {
		t.Errorf("by resolver %v", c.Stats().ByResolver)
	}
	if nr := c.Stats().NoResolver; len(nr) != 0 {
		t.Errorf("no resolver %+v: a credential looked up has one", nr)
	}
	b, _ := json.Marshal(append(rec.all(), Learned{}))
	sb, _ := json.Marshal(c.Stats())
	if strings.Contains(string(b)+string(sb), "FAKE") {
		t.Errorf("a record or the stats hold the token: %s %s", b, sb)
	}
}

// One whose lookup fails, however it fails, behaves exactly as it did before
// it was looked up: its record is today's no_lookup (type other, no status,
// no attempts, looked up again after NegativeTTL), it has no owner, it isn't
// a failure in /stats, and its calls count under no_resolver.
func TestOtherAnthropicKindFailingIsAsToday(t *testing.T) {
	hdrs := map[string]string{"x-api-key": otherTok, "user-agent": "curl/8.7.1", ":path": "/v1/messages"}
	// Today's record and stats, from the resolvers before the catch-all.
	clk := &clock{t: time.Unix(1e9, 0)}
	before := &records{}
	old := New(Config{Lookup: true, Resolvers: today(), Now: clk.now, Learned: before.add})
	for range 3 {
		if old.Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs) != nil {
			t.Fatal("today's resolvers looked it up")
		}
	}
	if len(before.all()) != 1 {
		t.Fatalf("today's records %+v", before.all())
	}
	wantRec := stated(before.all()[0])
	wantNR := old.Stats().NoResolver

	for name, serve := range map[string]http.HandlerFunc{
		"401": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
		"403": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
		"challenge": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(403)
		},
		"503":       func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) },
		"bad shape": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"error":"x"}`)) },
		"timeout": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); serve(w, r) }))
			defer s.Close()
			clk := &clock{t: time.Unix(1e9, 0)}
			rec := &records{}
			c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Timeout: 100 * time.Millisecond, Now: clk.now, Learned: rec.add})
			if p := c.Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs); p == nil || !p.Wait(3*time.Second) {
				t.Fatal("no lookup, or it didn't end")
			}
			for range 2 {
				if c.Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs) != nil {
					t.Fatal("looked up again within NegativeTTL")
				}
			}
			got := rec.all()
			if len(got) != 1 || stated(got[0]) != wantRec {
				t.Fatalf("records %+v\nwant one: %+v", got, wantRec)
			}
			if got[0].TokenKind != "sk-ant-admin01" {
				t.Errorf("token kind %q", got[0].TokenKind)
			}
			if _, ok := c.Get("kh-o"); ok {
				t.Error("a credential whose lookup failed is known")
			}
			st := c.Stats()
			if len(st.RecentFailures) != 0 {
				t.Errorf("recent failures %+v: an unknown kind's refusal is expected, not a failure", st.RecentFailures)
			}
			if fmt.Sprint(st.NoResolver) != fmt.Sprint(wantNR) {
				t.Errorf("no resolver\n got %+v\nwant %+v", st.NoResolver, wantNR)
			}
			// Tried again once NegativeTTL is over, as today's record says.
			clk.add(time.Hour)
			if p := c.Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs); p == nil || !p.Wait(3*time.Second) || asked.Load() != 2 {
				t.Errorf("not looked up again after NegativeTTL (%d lookups)", asked.Load())
			}
		})
	}
}

// With lookups off, or Anthropic's not looked up, such a credential is
// today's other, never the catch-all resolver's name.
func TestOtherAnthropicKindWithoutLookups(t *testing.T) {
	hdrs := map[string]string{"x-api-key": otherTok}
	for name, cfg := range map[string]Config{
		"lookups off":             {Lookup: false},
		"anthropic not looked up": {Lookup: true, Providers: []string{"openai"}},
	} {
		rec := &records{}
		cfg.Learned = rec.add
		if New(cfg).Begin("kh-o", "sk-ant…0001", "api.anthropic.com", hdrs) != nil {
			t.Fatalf("%s: a lookup started", name)
		}
		if got := rec.all(); len(got) != 1 || got[0].Type != "other" || got[0].Outcome != "no_lookup" || got[0].TokenKind != "sk-ant-admin01" {
			t.Errorf("%s: records %+v", name, got)
		}
	}
}

// Every record carries the token's kind, never more of the token.
func TestRecordsCarryTheTokenKind(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer s.Close()
	rec := &records{}
	c := New(Config{Lookup: true, Origin: s.URL, Client: s.Client(), Learned: rec.add})
	for kh, h := range map[string]map[string]string{
		"sk-ant-oat01": {"authorization": "Bearer " + oauthTok},
		"sk-ant-api03": {"x-api-key": apiKey},
		"sk-ant-si":    {"authorization": "Bearer sk-ant-si-FAKEworkerTOKEN01"},
	} {
		c.Begin(kh, "sk-ant…0001", "api.anthropic.com", h).Wait(2 * time.Second)
	}
	c.Begin("other", "AIzaFA…", "generativelanguage.googleapis.com", map[string]string{"x-goog-api-key": "AIzaFAKEgeminiKEY"})
	got := rec.all()
	if len(got) != 4 {
		t.Fatalf("records %+v", got)
	}
	for _, l := range got {
		if l.TokenKind != l.KeyHash {
			t.Errorf("%s: token kind %q", l.KeyHash, l.TokenKind)
		}
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "FAKE") {
		t.Errorf("a record holds the token: %s", b)
	}
}
