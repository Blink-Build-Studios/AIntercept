package observer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// What the pod learns becomes rows (handoff §11U): a lookup's credential and
// account, an organization alone (a credential row with the org, no account
// row), a failure (its outcome and status, no owner), and an observed
// response's credential (its own row names the account). Never the token.
func TestIdentityRows(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/oauth/profile" && r.Header.Get("Authorization") == "Bearer sk-ant-oat01-FAKEgoneTOKENobserver01":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/oauth/profile":
			_, _ = w.Write([]byte(`{"account":{"uuid":"acc-1","email":"a@example.com","full_name":"Ada Example"},"organization":{"uuid":"org-1","name":"Example Co"}}`))
		case r.URL.Path == "/v1/organizations/me":
			_, _ = w.Write([]byte(`{"id":"org-1","type":"organization","name":"Example Co"}`))
		}
	}))
	defer p.Close()
	t.Setenv("OBSERVER_IDENTITY_TEST_ORIGIN", p.URL)
	cfg := identityFromEnv()
	if !cfg.cache.Lookup || cfg.wait != 300*time.Millisecond || cfg.enforceWait != 300*time.Millisecond || cfg.cache.TTL != 24*time.Hour {
		t.Fatalf("defaults %+v", cfg)
	}
	var mu sync.Mutex
	var rows []events.Event
	ids, _ := setupIdentity(context.Background(), cfg, "pod-1", func(e events.Event) { mu.Lock(); rows = append(rows, e); mu.Unlock() })
	ua := map[string]string{"user-agent": "claude-cli/2.1.308 (external, cli)"}
	with := func(k, v string) map[string]string { return map[string]string{k: v, "user-agent": ua["user-agent"]} }
	ids.Begin("kh-oauth", "sk-ant…0001", "api.anthropic.com", with("authorization", "Bearer sk-ant-oat01-FAKEoauthTOKENobserver1")).Wait(2 * time.Second)
	ids.Begin("kh-key", "sk-ant…0002", "api.anthropic.com", with("x-api-key", "sk-ant-api03-FAKEapiKEYobserver00001")).Wait(2 * time.Second)
	ids.Begin("kh-gone", "sk-ant…0004", "api.anthropic.com", with("authorization", "Bearer sk-ant-oat01-FAKEgoneTOKENobserver01")).Wait(2 * time.Second)
	ids.Observe(&events.Event{Host: "api.anthropic.com", Path: "/api/claude_cli/bootstrap", Status: 200, KeyHash: "kh-seen", KeyHint: "sk-ant…0003",
		Client: ua, Auth: &events.AuthIdentity{AccountID: "acc-2", Email: "b@example.com"}})
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		mu.Lock()
		n := len(rows)
		mu.Unlock()
		if n >= 4 {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(rows) != 4 {
		t.Fatalf("rows %+v, want four", rows)
	}
	byKey := map[string]events.Event{}
	for _, r := range rows {
		if r.Phase != events.PhaseCredential || r.ObserverInstance != "pod-1" || r.Credential == nil {
			t.Fatalf("row %+v", r)
		}
		byKey[r.KeyHash] = r
	}
	at := func(r events.Event, d time.Duration) int64 { return r.TimestampNS + int64(d) }
	l, k, g, o := byKey["kh-oauth"], byKey["kh-key"], byKey["kh-gone"], byKey["kh-seen"]
	if want := (events.Credential{AccountID: "acc-1", Source: "lookup", Outcome: "person", Type: "anthropic-oauth", Provider: "anthropic",
		Host: "api.anthropic.com", Client: "claude-cli/2.1.308", OrgID: "org-1", Org: "Example Co", NextNS: at(l, 24*time.Hour), TokenKind: "sk-ant-oat01"}); l.KeyHint != "sk-ant…0001" ||
		*l.Credential != want || l.Auth == nil || l.Auth.Email != "a@example.com" || l.Auth.Org != "Example Co" {
		t.Errorf("lookup row %+v %+v", l, l.Credential)
	}
	if want := (events.Credential{Source: "lookup", Outcome: "org_only", Type: "anthropic-key", Provider: "anthropic",
		Host: "api.anthropic.com", Client: "claude-cli/2.1.308", OrgID: "org-1", Org: "Example Co", NextNS: at(k, 24*time.Hour), TokenKind: "sk-ant-api03"}); *k.Credential != want || k.Auth != nil {
		t.Errorf("org-only row %+v %+v", k, k.Credential)
	}
	if want := (events.Credential{Source: "lookup", Outcome: "refused", HTTPStatus: 401, Attempts: 1, Type: "anthropic-oauth", Provider: "anthropic",
		Host: "api.anthropic.com", Client: "claude-cli/2.1.308", NextNS: at(g, time.Hour), TokenKind: "sk-ant-oat01"}); *g.Credential != want || g.Auth != nil {
		t.Errorf("failed row %+v %+v", g, g.Credential)
	}
	if want := (events.Credential{AccountID: "acc-2", Source: "observed", Outcome: "person", Type: "anthropic-oauth", Provider: "anthropic",
		Host: "api.anthropic.com", Client: "claude-cli/2.1.308", NextNS: at(o, 24*time.Hour)}); *o.Credential != want || o.Auth != nil {
		t.Errorf("observed row %+v %+v", o, o.Credential)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "FAKE") {
		t.Errorf("a row holds the token: %s", b)
	}
}

// collect is a sink that keeps every row.
type collect struct {
	mu   sync.Mutex
	rows []events.Event
}

func (c *collect) Emit(e events.Event) error {
	c.mu.Lock()
	c.rows = append(c.rows, e)
	c.mu.Unlock()
	return nil
}
func (c *collect) Flush() error { return nil }

// Graceful shutdown with account responses still in the processor's buffer
// (each links an unseen credential, so each is learned while it drains) and a
// lookup in flight: nothing panics, the in-flight lookup's row is recorded,
// and the processor is closed last. The observer shuts down in this order.
func TestIdentityShutdown(t *testing.T) {
	release := make(chan struct{})
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"account":{"uuid":"acc-slow","email":"s@example.com"}}`))
	}))
	defer p.Close()
	t.Setenv("OBSERVER_IDENTITY_TEST_ORIGIN", p.URL)
	sink := &collect{}
	var proc *events.Processor
	ids, stop := setupIdentity(context.Background(), identityFromEnv(), "pod-1", func(e events.Event) { proc.Offer(e) })
	proc = events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 4096, OnComplete: func(e *events.Event) { ids.Observe(e) }})
	ids.Begin("kh-slow", "sk-ant…0009", "api.anthropic.com", map[string]string{"authorization": "Bearer sk-ant-oat01-FAKE"})
	for i := range 500 {
		proc.Offer(events.Event{Phase: events.PhaseComplete, Host: "api.anthropic.com", Path: "/api/oauth/profile", Status: 200,
			KeyHash: "kh-" + strconv.Itoa(i), Auth: &events.AuthIdentity{AccountID: "acc-" + strconv.Itoa(i), Email: "a@example.com"}})
	}
	go func() { time.Sleep(50 * time.Millisecond); close(release) }()
	stop()       // waits for the lookup in flight, records it, stops the rows
	proc.Close() // drains: what it learns now is dropped, never sent to a closed buffer
	proc.Offer(events.Event{Phase: events.PhaseVerdict})
	sink.mu.Lock()
	defer sink.mu.Unlock()
	slow := false
	for _, e := range sink.rows {
		slow = slow || e.Phase == events.PhaseCredential && e.KeyHash == "kh-slow"
	}
	if !slow {
		t.Error("the in-flight lookup's credential row was lost")
	}
}
