package extproc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

// Override mode (docs/OVERRIDE.md): the override listener's streams carry
// gRPC metadata naming their role. Its gate stream (request headers only,
// blocking) decides the org check and tells the call's own stream in a header;
// the call's stream records the call as its upstream's, with the alias and the
// check.

// overrideStream is a fakeStream whose context carries the override
// listener's metadata for role (OverrideGate or OverrideCall).
type overrideStream struct {
	fakeStream
	role string
}

func (s *overrideStream) Context() context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(OverrideMetadataKey, s.role))
}

type fakeOwners map[string]identity.Owner

func (o fakeOwners) Get(keyHash string) (identity.Known, bool) {
	ow, ok := o[keyHash]
	return identity.Known{Owner: ow, How: "lookup"}, ok
}

const (
	okOrg      = "org-allowed"
	foreignOrg = "org-foreign"
	salt       = "s"
)

// keyOf is a credential's key hash, as the server computes it.
func keyOf(token string) string {
	return events.HashAPIKey(map[string]string{"x-api-key": token}, salt)
}

type overrideRig struct {
	srv  *Server
	sink *memSink
	proc *events.Processor
	gate *override.Gate
}

func newOverrideRig(t *testing.T, owners override.Owners, ids *identity.Cache, cfg override.Config) *overrideRig {
	t.Helper()
	if cfg.Aliases == nil {
		cfg.Aliases = map[string]string{"claude.example.com": "api.anthropic.com", "codex.example.com": "chatgpt.com"}
	}
	if cfg.Organizations == nil && !cfg.AllowAny {
		cfg.Organizations = map[string][]string{override.ProviderAnthropic: {okOrg}, override.ProviderChatGPT: {okOrg}}
	}
	if owners == nil && ids != nil {
		owners = ids
	}
	g, err := override.New(cfg, owners)
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{}
	proc := events.NewProcessor(sink, events.ProcessorConfig{BufferSize: 256})
	return &overrideRig{sink: sink, proc: proc, gate: g, srv: New(Config{Processor: proc, InstanceID: "t", KeyHashSalt: salt,
		ClientIPHeaders: []string{"cf-connecting-ip"}, Override: g, Identities: ids, EnforceIdentityWait: 50 * time.Millisecond})}
}

// events closes the processor and returns what it recorded.
func (r *overrideRig) events() []events.Event {
	r.proc.Close()
	return r.sink.ev
}

func withPeer(req *extprocv3.ProcessingRequest, peer string) *extprocv3.ProcessingRequest {
	req.Attributes = map[string]*structpb.Struct{extProcAttributesKey: {Fields: map[string]*structpb.Value{
		"source.address": structpb.NewStringValue(peer)}}}
	return req
}

func aliasCall(token string, extra ...string) *extprocv3.ProcessingRequest {
	kv := append([]string{":authority", "claude.example.com", ":method", "POST", ":path", "/v1/messages",
		"content-type", "application/json", "x-api-key", token}, extra...)
	return withPeer(eReqHeaders(false, kv...), "198.51.100.7:4242")
}

// gateSet is the header a gate response sets, or "".
func gateSet(r *extprocv3.ProcessingResponse, name string) string {
	for _, h := range r.GetRequestHeaders().GetResponse().GetHeaderMutation().GetSetHeaders() {
		if h.GetHeader().GetKey() == name {
			return string(h.GetHeader().GetRawValue())
		}
	}
	return ""
}

// A credential the provider confirmed in an allowed org passes: the gate
// tells the call's stream (its header) and records nothing itself.
func TestGateAllows(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{keyOf("sk-ant-api-ok"): {OrgID: okOrg}}, nil, override.Config{})
	s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{aliasCall("sk-ant-api-ok")}}, role: OverrideGate}
	if err := r.srv.Process(s); err != nil {
		t.Fatal(err)
	}
	if len(s.sent) != 1 || gateSet(s.sent[0], OrgCheckHeader) != override.CheckAllowed || gateSet(s.sent[0], OrgHeader) != okOrg {
		t.Fatalf("gate answered %v; want request headers with %s: allowed", s.sent, OrgCheckHeader)
	}
	if ev := r.events(); len(ev) != 0 {
		t.Errorf("the gate recorded %d events; the call's own stream records it", len(ev))
	}
}

// A credential the provider places in another org is refused before the call
// goes upstream: 403 in the provider's own error shape, recorded as the
// upstream's call with the alias and org_check denied.
func TestGateDenies(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{keyOf("sk-ant-api-foreign"): {OrgID: foreignOrg}}, nil, override.Config{})
	s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{aliasCall("sk-ant-api-foreign")}}, role: OverrideGate}
	if err := r.srv.Process(s); err != nil {
		t.Fatal(err)
	}
	im := s.sent[0].GetImmediateResponse()
	if im == nil || im.GetStatus().GetCode() != 403 {
		t.Fatalf("want a 403, got %v", s.sent)
	}
	var body struct {
		Type  string `json:"type"`
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(im.GetBody(), &body); err != nil || body.Type != "error" || body.Error.Type != "permission_error" ||
		body.Error.Message != override.Message {
		t.Errorf("body %s: want Anthropic's error shape with %q", im.GetBody(), override.Message)
	}
	var complete *events.Event
	for _, e := range r.events() {
		if e.Phase == events.PhaseComplete {
			complete = &e
		}
	}
	if complete == nil || complete.Status != 403 || complete.Host != "api.anthropic.com" || complete.Alias != "claude.example.com" ||
		complete.OrgCheck != override.CheckDenied || !strings.Contains(complete.Error, "org") || complete.IP != "198.51.100.7" {
		t.Fatalf("complete row %+v", complete)
	}
}

// Each provider's refusal is in its own error shape.
func TestGateDenialShapes(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{
		Aliases:       map[string]string{"codex.example.com": "chatgpt.com", "openai.example.com": "api.openai.com"},
		Organizations: map[string][]string{override.ProviderOpenAI: {okOrg}, override.ProviderChatGPT: {okOrg}},
	})
	for _, c := range []struct{ alias, path, header, want string }{
		{"openai.example.com", "/v1/responses", "openai-organization", `"type":"invalid_request_error"`},
		{"codex.example.com", "/backend-api/codex/responses", "chatgpt-account-id", `"detail":`},
	} {
		req := withPeer(eReqHeaders(false, ":authority", c.alias, ":method", "POST", ":path", c.path,
			"authorization", "Bearer sk-x", c.header, foreignOrg), "198.51.100.7:1")
		s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{req}}, role: OverrideGate}
		if err := r.srv.Process(s); err != nil {
			t.Fatal(err)
		}
		im := s.sent[0].GetImmediateResponse()
		if im == nil || im.GetStatus().GetCode() != 403 || !strings.Contains(string(im.GetBody()), c.want) {
			t.Errorf("%s naming a foreign org: %v; want 403 with %s", c.alias, s.sent, c.want)
		}
	}
	r.proc.Close()
}

// A new credential waits for its lookup (up to the enforce wait); a lookup
// that takes longer leaves it unknown, and it's allowed.
func TestGateWaitsForTheLookup(t *testing.T) {
	var delay time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		_, _ = w.Write([]byte(`{"id":"` + okOrg + `","type":"organization","name":"Example"}`))
	}))
	defer srv.Close()
	for _, c := range []struct {
		name  string
		delay time.Duration
		want  string
	}{{"answered in time", 0, override.CheckAllowed}, {"too slow", 400 * time.Millisecond, override.CheckUnknown}} {
		t.Run(c.name, func(t *testing.T) {
			delay = c.delay
			ids := identity.New(identity.Config{Lookup: true, Origin: srv.URL, Timeout: 2 * time.Second})
			defer ids.Close()
			r := newOverrideRig(t, nil, ids, override.Config{})
			s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{aliasCall("sk-ant-api03-new")}}, role: OverrideGate}
			if err := r.srv.Process(s); err != nil {
				t.Fatal(err)
			}
			if got := gateSet(s.sent[0], OrgCheckHeader); got != c.want {
				t.Errorf("org check %q, want %q", got, c.want)
			}
			r.proc.Close()
		})
	}
}

// The call's own stream records it as its upstream's: host and :authority
// the upstream, the alias, the gate's check, the peer Envoy determined as its
// IP (never a client header), and no gate header.
func TestOverrideCallRecord(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "c", override: true}
	r.srv.handle(st, aliasCall("sk-ant-api-ok", OrgCheckHeader, override.CheckAllowed, OrgHeader, okOrg,
		"cf-connecting-ip", "203.0.113.99"))
	r.srv.handle(st, eRespHeaders(":status", "200", "anthropic-organization-id", okOrg))
	r.srv.handle(st, eRespBody([]byte("{}"), true))
	var saw bool
	for _, e := range r.events() {
		switch e.Phase {
		case events.PhaseRequestHeaders:
			saw = true
			if e.Host != "api.anthropic.com" || e.Headers[":authority"] != "api.anthropic.com" || e.Alias != "claude.example.com" ||
				e.OrgCheck != override.CheckAllowed || e.IP != "198.51.100.7" {
				t.Errorf("request headers row %+v", e)
			}
			for k := range e.Headers {
				if strings.HasPrefix(k, "x-aintercept-") {
					t.Errorf("recorded the gate's header %s", k)
				}
			}
		case events.PhaseComplete:
			if e.Host != "api.anthropic.com" || e.Alias != "claude.example.com" || e.OrgCheck != override.CheckAllowed {
				t.Errorf("complete row %+v", e)
			}
		}
	}
	if !saw {
		t.Fatal("no request headers row")
	}
}

// Without the gate's header (it timed out or failed: Envoy fails open) the
// call is recorded skipped; with allowAnyOrganization (no gate) unchecked.
func TestOverrideCallWithoutGate(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  override.Config
		want string
	}{{"gate silent", override.Config{}, override.CheckSkipped}, {"allow any", override.Config{AllowAny: true}, override.CheckUnchecked}} {
		t.Run(c.name, func(t *testing.T) {
			r := newOverrideRig(t, fakeOwners{}, nil, c.cfg)
			st := &streamState{correlationID: "c", override: true}
			r.srv.handle(st, aliasCall("sk-ant-api-x"))
			for _, e := range r.events() {
				if e.Phase == events.PhaseRequestHeaders && e.OrgCheck != c.want {
					t.Errorf("org_check %q, want %q", e.OrgCheck, c.want)
				}
			}
		})
	}
}

// A response that names another org than the one checked is recorded as a
// mismatch and counted; the org it names gates the credential's next call.
func TestOverrideMismatch(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "c", override: true}
	r.srv.handle(st, aliasCall("sk-ant-api-m", OrgCheckHeader, override.CheckAllowed, OrgHeader, okOrg))
	r.srv.handle(st, eRespHeaders(":status", "200", "anthropic-organization-id", foreignOrg))
	r.srv.handle(st, eRespBody([]byte("{}"), true))
	var complete *events.Event
	for _, e := range r.events() {
		if e.Phase == events.PhaseComplete {
			complete = &e
		}
	}
	if complete == nil || complete.OrgCheck != override.CheckMismatch {
		t.Fatalf("complete row %+v; want org_check mismatch", complete)
	}
	if s := r.gate.Stats(); s.Mismatches != 1 {
		t.Errorf("mismatches %d, want 1", s.Mismatches)
	}
	if v := r.gate.Decide(keyOf("sk-ant-api-m"), "api.anthropic.com", nil); v.Check != override.CheckDenied {
		t.Errorf("next call: %+v; want denied (the response's org)", v)
	}
}

// A transparent call teaches the gate too: its response's org gates the
// credential's override calls. Its rows carry no alias or check, and a
// client's copy of the gate's header means nothing on it.
func TestTransparentCallTeachesTheGate(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "c"}
	r.srv.handle(st, withPeer(eReqHeaders(false, ":authority", "api.anthropic.com", ":method", "POST", ":path", "/v1/messages",
		"x-api-key", "sk-ant-api-t", OrgCheckHeader, override.CheckAllowed), "198.51.100.7:1"))
	r.srv.handle(st, eRespHeaders(":status", "200", "anthropic-organization-id", foreignOrg))
	r.srv.handle(st, eRespBody([]byte("{}"), true))
	for _, e := range r.events() {
		if e.Alias != "" || e.OrgCheck != "" {
			t.Errorf("transparent row %s has alias %q, org_check %q", e.Phase, e.Alias, e.OrgCheck)
		}
	}
	if v := r.gate.Decide(keyOf("sk-ant-api-t"), "api.anthropic.com", nil); v.Check != override.CheckDenied {
		t.Errorf("override call after a transparent one: %+v; want denied", v)
	}
}

// An unknown alias (Envoy 404s it) is passed by the gate untouched.
func TestGateUnknownAlias(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	req := withPeer(eReqHeaders(true, ":authority", "nope.example.com", ":method", "GET", ":path", "/"), "198.51.100.7:1")
	s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{req}}, role: OverrideGate}
	if err := r.srv.Process(s); err != nil {
		t.Fatal(err)
	}
	if len(s.sent) != 1 || s.sent[0].GetRequestHeaders() == nil || gateSet(s.sent[0], OrgCheckHeader) != "" {
		t.Errorf("got %v", s.sent)
	}
	r.proc.Close()
}

// The gate's refusal is Envoy's local reply, and it passes the call
// filters' response side: their streams see a response to a request they
// never saw. The gate recorded the call; they record nothing.
func TestOverrideCallSkipsTheGatesRefusal(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "c", override: true}
	for _, req := range []*extprocv3.ProcessingRequest{
		eRespHeaders(":status", "403", "content-type", "application/json"),
		eRespBody([]byte(`{"type":"error"}`), true),
	} {
		if out := r.srv.handle(st, req); out == nil {
			t.Fatal("no answer")
		}
	}
	est := &streamState{correlationID: "e", override: true, enforce: true, enf: &enforceState{}}
	r.srv.enforceHandle(est, eRespHeaders(":status", "403"))
	if out := r.srv.enforceHandle(est, eRespBody([]byte("x"), true)); len(out) != 1 {
		t.Errorf("enforce: %v; want the body passed on", out)
	} else if b, eos := streamed(out[0]); string(b) != "x" || !eos {
		t.Errorf("enforce passed %q eos=%v", b, eos)
	}
	if ev := r.events(); len(ev) != 0 {
		t.Errorf("recorded %d events for the gate's refusal: %+v", len(ev), ev)
	}
}

// A request naming its org twice, differently, is refused: the gate can't
// know which one the provider acts on.
func TestGateRefusesAmbiguousOrg(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{keyOf("sk-x"): {AccountID: okOrg, Memberships: okOrg + " " + foreignOrg}}, nil, override.Config{})
	req := withPeer(eReqHeaders(false, ":authority", "codex.example.com", ":method", "POST", ":path", "/backend-api/codex/responses",
		"x-api-key", "sk-x", "chatgpt-account-id", foreignOrg, "Chatgpt-Account-Id", okOrg), "198.51.100.7:1")
	s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{req}}, role: OverrideGate}
	if err := r.srv.Process(s); err != nil {
		t.Fatal(err)
	}
	if im := s.sent[0].GetImmediateResponse(); im == nil || im.GetStatus().GetCode() != 403 {
		t.Errorf("got %v; want 403", s.sent)
	}
	r.proc.Close()
}

// A request with more than one credential is refused before the gate
// decides: the provider may authenticate with another one than the key
// hash names (Anthropic prefers x-api-key to a bearer). Every value Envoy
// passed is checked, not the flattened map's last.
func TestGateRefusesMultipleCredentials(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{keyOf("sk-ant-api-ok"): {OrgID: okOrg}}, nil, override.Config{})
	for name, kv := range map[string][]string{
		"bearer and x-api-key":           {"authorization", "Bearer garbage", "x-api-key", "sk-ant-api-foreign"},
		"x-api-key twice":                {"x-api-key", "sk-ant-api-foreign", "x-api-key", "sk-ant-api-ok"},
		"x-api-key twice, the other way": {"x-api-key", "sk-ant-api-ok", "x-api-key", "sk-ant-api-foreign"},
	} {
		req := withPeer(eReqHeaders(false, append([]string{":authority", "claude.example.com", ":method", "POST", ":path", "/v1/messages"}, kv...)...), "198.51.100.7:1")
		s := &overrideStream{fakeStream: fakeStream{reqs: []*extprocv3.ProcessingRequest{req}}, role: OverrideGate}
		if err := r.srv.Process(s); err != nil {
			t.Fatal(err)
		}
		im := s.sent[0].GetImmediateResponse()
		if im == nil || im.GetStatus().GetCode() != 403 || !strings.Contains(string(im.GetBody()), `"type":"permission_error"`) {
			t.Errorf("%s: %v; want a 403 in Anthropic's shape", name, s.sent)
		}
	}
	var denied int
	for _, e := range r.events() {
		if e.Phase == events.PhaseComplete {
			if e.OrgCheck != override.CheckDenied || !strings.Contains(e.Error, "multiple_credentials") {
				t.Errorf("record %q %q", e.OrgCheck, e.Error)
			}
			denied++
		}
	}
	if denied != 3 {
		t.Errorf("%d refusals recorded, want 3", denied)
	}
}

// A refused response's org header teaches the gate nothing.
func TestOverrideLearnsOnlyFromSuccess(t *testing.T) {
	r := newOverrideRig(t, fakeOwners{}, nil, override.Config{})
	st := &streamState{correlationID: "c", override: true}
	r.srv.handle(st, aliasCall("sk-ant-api-401"))
	r.srv.handle(st, eRespHeaders(":status", "401", "anthropic-organization-id", okOrg))
	r.srv.handle(st, eRespBody([]byte("{}"), true))
	r.proc.Close()
	if v := r.gate.Decide(keyOf("sk-ant-api-401"), "api.anthropic.com", nil); v.Check != override.CheckUnknown {
		t.Errorf("after a 401 naming an allowed org: %+v, want unknown", v)
	}
}
