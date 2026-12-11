package extproc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

const nbsp = " "

// A blank Authorization, or a blank or no-break-space repeat of x-api-key,
// beside another org's key can't empty the key hash (issue #150): the gate
// reads the credential as events.CredentialConflict does, learns the key's
// org and refuses it, instead of deciding unknown.
func TestGateKeyHashSeesEveryValue(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{keyOf("sk-ant-api-foreign"): {OrgID: foreignOrg}}, nil, override.Config{})
	for name, kv := range map[string][]string{
		"a blank bearer":                   {"authorization", "Bearer " + nbsp, "x-api-key", "sk-ant-api-foreign"},
		"an empty authorization":           {"authorization", "", "x-api-key", "sk-ant-api-foreign"},
		"x-api-key, then a blank one":      {"x-api-key", "sk-ant-api-foreign", "x-api-key", ""},
		"a blank x-api-key, then one":      {"x-api-key", " ", "x-api-key", "sk-ant-api-foreign"},
		"x-api-key, then a no-break space": {"x-api-key", "sk-ant-api-foreign", "x-api-key", nbsp},
	} {
		req := withPeer(eReqHeaders(false, append([]string{":authority", "claude.example.com", ":method", "POST", ":path", "/v1/messages"}, kv...)...), "198.51.100.7:1")
		s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{req}}, role: OverrideGate}
		if err := r.srv.Process(s); err != nil {
			t.Fatal(err)
		}
		im := s.sent[0].GetImmediateResponse()
		if im == nil || im.GetStatus().GetCode() != 403 || im.GetDetails() != "aintercept_org_gate" {
			t.Errorf("%s: %v; want the foreign key refused", name, s.sent)
		}
	}
	for _, e := range r.events() {
		if e.Phase == events.PhaseComplete && (e.KeyHash != keyOf("sk-ant-api-foreign") || e.OrgCheck != override.CheckDenied) {
			t.Errorf("refusal recorded with key %q, check %q", e.KeyHash, e.OrgCheck)
		}
	}
}

// A transparent request with more than one credential is recorded as such,
// with the key hash of the one its provider authenticates with, and counted.
func TestTransparentCredentialConflictRecorded(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "two"}
	r.srv.handle(st, eReqHeaders(true, ":authority", "api.anthropic.com", ":method", "GET", ":path", "/v1/models",
		"authorization", "Bearer sk-ant-oat01-other", "x-api-key", "sk-ant-api-mine"))
	r.srv.handle(st, eRespHeaders(":status", "200"))
	r.srv.handle(st, eRespBody([]byte("{}"), true))
	one := &streamState{correlationID: "one"}
	r.srv.handle(one, eReqHeaders(true, ":authority", "api.anthropic.com", ":method", "GET", ":path", "/v1/models",
		"authorization", "Bearer "+nbsp, "x-api-key", "sk-ant-api-mine"))
	r.srv.handle(one, eRespHeaders(":status", "200"))
	r.srv.handle(one, eRespBody([]byte("{}"), true))
	if n := r.srv.CredentialConflicts(); n != 1 {
		t.Errorf("%d conflicts counted, want 1", n)
	}
	var rows int
	for _, e := range r.events() {
		if e.Phase != events.PhaseRequestHeaders && e.Phase != events.PhaseComplete {
			continue
		}
		rows++
		if e.KeyHash != keyOf("sk-ant-api-mine") {
			t.Errorf("%s %s: key hash %q, want x-api-key's (Anthropic authenticates with it)", e.CorrelationID, e.Phase, e.KeyHash)
		}
		want := map[string]string{"two": "multiple_credentials", "one": ""}[e.CorrelationID]
		if e.CredentialConflict != want {
			t.Errorf("%s %s: credential_conflict %q, want %q", e.CorrelationID, e.Phase, e.CredentialConflict, want)
		}
	}
	if rows != 4 {
		t.Errorf("%d rows, want 4", rows)
	}
}

// flattenHeaders keeps a credential header's first set value (what every
// reader of the credential takes), never lets a blank repeat replace a set
// value, and joins Cookie headers.
func TestFlattenHeaders(t *testing.T) {
	hm := &corev3.HeaderMap{}
	for _, kv := range [][2]string{
		{"X-Api-Key", " "}, {"x-api-key", "first"}, {"x-api-key", "second"}, {"x-api-key", ""},
		{"authorization", "Bearer a"}, {"Authorization", "Bearer b"},
		{"accept", "a"}, {"accept", "b"}, {"user-agent", "ua"}, {"user-agent", nbsp},
		{"cookie", "a=1"}, {"cookie", ""}, {"cookie", "sessionKey=s"},
	} {
		hm.Headers = append(hm.Headers, &corev3.HeaderValue{Key: kv[0], RawValue: []byte(kv[1])})
	}
	got := flattenHeaders(hm)
	for k, want := range map[string]string{"x-api-key": "first", "authorization": "Bearer a", "accept": "b", "user-agent": "ua", "cookie": "a=1; sessionKey=s"} {
		if got[k] != want {
			t.Errorf("%s: %q, want %q", k, got[k], want)
		}
	}
}

// The gate's lookups, and an override call's, use override mode's own lookup
// budget (issue #150): a flood of credential-shaped keys through the alias is
// counted on /stats, and transparent traffic's lookups still start.
func TestGateLookupsUseTheOverrideBudget(t *testing.T) {
	var asked atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer provider.Close()
	ids := identity.New(identity.Config{Lookup: true, Origin: provider.URL, Client: provider.Client(),
		Override: identity.Budget{MaxInFlight: 1, RatePerSecond: 0.001, Burst: 2, MaxEntries: 8}})
	defer ids.Close()
	r := newOverrideRig(t, nil, ids, override.Config{})
	for i := range 20 {
		s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{aliasCall(fmt.Sprintf("sk-ant-api03-FAKEflood%030d", i))}}, role: OverrideGate}
		if err := r.srv.Process(s); err != nil {
			t.Fatal(err)
		}
		st := &streamState{correlationID: fmt.Sprintf("c%d", i), override: true}
		r.srv.handle(st, aliasCall(fmt.Sprintf("sk-ant-api03-FAKEflood%030d", i)))
	}
	r.proc.Close()
	s := ids.Stats()
	if s.Override.RateLimited < 18 || asked.Load() > 2 {
		t.Errorf("override stats %+v, %d lookups asked; want the burst of 2 at most", s.Override, asked.Load())
	}
	if s.Entries != 0 || s.InFlight != 0 {
		t.Errorf("transparent entries %d, in flight %d; the flood's are the override partition's", s.Entries, s.InFlight)
	}
	if ids.Begin(keyOf("sk-ant-api03-mine"), "sk-ant…mine", "api.anthropic.com", map[string]string{"x-api-key": "sk-ant-api03-mine"}) == nil {
		t.Error("a transparent lookup didn't start after the flood")
	}
}
