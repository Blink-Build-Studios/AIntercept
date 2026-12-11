package extproc

import (
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc/metadata"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

// Override mode (docs/OVERRIDE.md): a client sets its base URL to an alias
// host, and the override listener sends its calls to the alias's upstream
// with the same rules as transparent interception. The listener's ext_proc
// filters name their role in gRPC metadata (OverrideMetadataKey):
//
//   - OverrideGate: the org gate, a blocking filter that sees only request
//     headers, ahead of the others. It waits (up to the enforce identity wait)
//     for a new credential's lookup, decides (override.Gate), and either
//     refuses the call in the provider's own error shape, recording it, or
//     lets it on with its verdict in two request headers (OrgCheckHeader,
//     OrgHeader) for the call's own stream. Envoy strips any client copy of
//     them before the gate and both before upstream. Envoy fails open: when
//     the gate doesn't answer, the call's stream records it skipped.
//   - OverrideCall: the listener's observing and enforcing filters, which
//     record the call as transparent mode does, as its upstream's: its host
//     and :authority are the upstream, plus the alias and the org check. Its
//     IP is the peer Envoy determined (trusted proxies decide it there),
//     never a client header.

// OverrideMetadataKey is the gRPC metadata key naming an override listener
// stream's role.
const OverrideMetadataKey = "x-aintercept-override"

// The override listener's stream roles.
const (
	OverrideGate = "gate"
	OverrideCall = "call"
)

// The request headers the gate tells the call's stream its verdict in.
const (
	OrgCheckHeader = "x-aintercept-org-check"
	OrgHeader      = "x-aintercept-org"
)

// roleOf reads the stream's role from its gRPC metadata.
func roleOf(md metadata.MD) string {
	if v := md.Get(OverrideMetadataKey); len(v) > 0 {
		return v[0]
	}
	return ""
}

// noGate counts override streams the observer has no gate for (its
// OBSERVER_OVERRIDE_* settings missing), logged now and then.
var noGate atomic.Uint64

func warnNoGate() {
	if n := noGate.Add(1); n == 1 || n%1000 == 0 {
		slog.Warn("override: a stream from the override listener, but the observer has no override settings (OBSERVER_OVERRIDE_ALIASES): passed unchecked", "total", n)
	}
}

// processGate serves the org gate's stream: one request-headers message,
// answered with the verdict.
func (srv *Server) processGate(stream extprocv3.ExternalProcessor_ProcessServer, st *streamState) error {
	req, err := stream.Recv()
	if err != nil {
		return nil // Envoy went away (it fails open)
	}
	h := req.GetRequestHeaders()
	if h == nil {
		return stream.Send(continueRequestHeaders())
	}
	return stream.Send(srv.gateDecide(st, req, h))
}

// gateDecide decides one request at the gate.
func (srv *Server) gateDecide(st *streamState, req *extprocv3.ProcessingRequest, h *extprocv3.HttpHeaders) *extprocv3.ProcessingResponse {
	g := srv.gate
	hdrs := flattenHeaders(h.GetHeaders())
	upstream, ok := g.Upstream(hdrs[":authority"])
	if g == nil || !ok {
		if g == nil {
			warnNoGate()
		}
		return continueRequestHeaders() // not an alias: Envoy answers 404
	}
	// The credential is read as the upstream's provider reads it (Anthropic
	// takes x-api-key before a bearer), from every value Envoy passed:
	// flattenHeaders keeps a credential header's first set one, as
	// events.CredentialConflict reads it, so a blank or repeated header
	// can't empty the key hash.
	hdrs[":authority"] = upstream
	keyHash := events.HashAPIKey(hdrs, srv.keyHashSalt)
	// More than one credential, or one repeated with different values: the
	// provider may authenticate with another than the key hash names
	// (Anthropic prefers x-api-key to a bearer), so it's refused, from every
	// value Envoy passed, not the flattened map's.
	if why := events.CredentialConflict(headerPairs(h)); why != "" {
		return srv.gateRefuse(st, req, h, override.Verdict{Check: override.CheckDenied}, why,
			"This endpoint accepts one credential per request.")
	}
	if keyHash != "" && srv.ids != nil {
		srv.ids.BeginOverride(keyHash, events.KeyHint(hdrs, srv.keyHintPrefix, srv.keyHintSuffix), upstream, hdrs).Wait(srv.enforceIDWait)
	}
	v := g.Decide(keyHash, upstream, hdrs)
	if org, ambiguous := namedTwice(upstream, h); ambiguous {
		// Two different orgs named: the provider may act in either, so the
		// call is refused whatever the one checked was.
		v = override.Verdict{Check: override.CheckDenied, Org: org}
	}
	if !v.Refuse() {
		set := []*corev3.HeaderValueOption{{Header: &corev3.HeaderValue{Key: OrgCheckHeader, RawValue: []byte(v.Check)},
			AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD}}
		if v.Org != "" {
			set = append(set, &corev3.HeaderValueOption{Header: &corev3.HeaderValue{Key: OrgHeader, RawValue: []byte(v.Org)},
				AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD})
		}
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{RequestHeaders: &extprocv3.HeadersResponse{
			Response: &extprocv3.CommonResponse{HeaderMutation: &extprocv3.HeaderMutation{SetHeaders: set}}}}}
	}
	return srv.gateRefuse(st, req, h, v, "organization_not_allowed", override.Message)
}

// gateRefuse refuses the call at the gate: the provider's own error shape,
// with code (the reason) and message. The call is recorded here (its own
// streams never see it), as enforce records a refused call. The Interceptor
// hears of it only in its record (OnCallComplete), as for an enforced
// refusal.
func (srv *Server) gateRefuse(st *streamState, req *extprocv3.ProcessingRequest, h *extprocv3.HttpHeaders, v override.Verdict, code, message string) *extprocv3.ProcessingResponse {
	st.override, st.gate = true, true
	st.orgCheck, st.checkedOrg = v.Check, v.Org
	st.ip, st.envoyID = peerAddress(req), envoyID(req)
	srv.observeHeaders(st, events.DirInbound, events.PhaseRequestHeaders, h)
	dn := denial{status: 403, reason: message, host: st.host, path: st.path, code: code}
	switch dn.format() {
	case events.APIAnthropicMessages:
		dn.errType = "permission_error"
	case events.APIOpenAIResponses, events.APIOpenAIChat:
		dn.errType = "invalid_request_error"
	}
	st.status = dn.wireStatus()
	st.denyReason = "org gate: " + code
	if v.Org != "" {
		st.denyReason += " (" + v.Org + ")"
	}
	srv.emitComplete(st)
	return refusal(dn, "aintercept_org_gate")
}

// headerPairs are the headers Envoy passed, in order, repeats included.
func headerPairs(h *extprocv3.HttpHeaders) [][2]string {
	var out [][2]string
	for _, hv := range h.GetHeaders().GetHeaders() {
		v := hv.GetValue()
		if v == "" && len(hv.GetRawValue()) > 0 {
			v = string(hv.GetRawValue())
		}
		out = append(out, [2]string{hv.GetKey(), v})
	}
	return out
}

// refusal is the response refusing a call with dn.
func refusal(dn denial, details string) *extprocv3.ProcessingResponse {
	var set []*corev3.HeaderValueOption
	h := dn.headers()
	for _, k := range slices.Sorted(maps.Keys(h)) {
		set = append(set, &corev3.HeaderValueOption{Header: &corev3.HeaderValue{Key: k, RawValue: []byte(h[k])}})
	}
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_ImmediateResponse{ImmediateResponse: &extprocv3.ImmediateResponse{
			Status:  &typev3.HttpStatus{Code: typev3.StatusCode(dn.wireStatus())},
			Headers: &extprocv3.HeaderMutation{SetHeaders: set},
			Body:    dn.body(),
			Details: details,
		}},
	}
}

// overrideRequest applies override mode to a call's request headers (raw,
// before anything reads them): the alias and the gate's verdict are taken
// off, and the host is the upstream's.
func (srv *Server) overrideRequest(st *streamState, hdrs map[string]string) {
	if !st.override {
		return
	}
	alias := strings.ToLower(hdrs[":authority"])
	if i := strings.LastIndexByte(alias, ':'); i >= 0 && !strings.Contains(alias[i:], "]") {
		alias = alias[:i]
	}
	st.alias = alias
	if up, ok := srv.gate.Upstream(alias); ok {
		hdrs[":authority"] = up
		if _, has := hdrs["host"]; has {
			hdrs["host"] = up
		}
	} else if srv.gate == nil {
		warnNoGate()
	}
	check, org := hdrs[OrgCheckHeader], hdrs[OrgHeader]
	delete(hdrs, OrgCheckHeader)
	delete(hdrs, OrgHeader)
	switch {
	case st.gate: // the gate's own record: its verdict is set
		check, org = st.orgCheck, st.checkedOrg
	case srv.gate.AllowAny():
		check = override.CheckUnchecked
	case check == "":
		check = override.CheckSkipped // the gate didn't answer; Envoy failed open
	}
	st.orgCheck, st.checkedOrg = check, org
	st.namedOrg = override.NamedOrg(hdrs[":authority"], hdrs)
}

// overrideResponse learns the org a response names for the credential (on
// every stream: a transparent call's teaches the gate too), and records an
// override call whose response names another org than the one checked.
func (srv *Server) overrideResponse(st *streamState, hdrs map[string]string) {
	if srv.gate == nil || st.keyHash == "" || st.synthetic {
		return
	}
	org := events.ProviderOrgID(hdrs)
	if org == "" {
		return
	}
	named := map[string]string{}
	if st.namedOrg != "" {
		named[namedOrgHeader(st.host)] = st.namedOrg
	} else if !st.override {
		if n := override.NamedOrg(st.host, st.reqHeaders); n != "" {
			named[namedOrgHeader(st.host)] = n
		}
	}
	if st.status < 200 || st.status > 299 {
		return // only a success vouches for the credential
	}
	srv.gate.Learn(st.keyHash, st.host, named, org, st.status)
	if st.alias != "" && st.checkedOrg != "" && org != st.checkedOrg && st.orgCheck != override.CheckDenied {
		st.orgCheck = override.CheckMismatch
		srv.gate.Mismatch()
	}
}

// namedOrgHeader is the header a request to host names its org in.
func namedOrgHeader(host string) string {
	if strings.EqualFold(host, "chatgpt.com") {
		return "chatgpt-account-id"
	}
	return "openai-organization"
}

// gateRefusal reports whether req is part of a response to a request this
// override call stream never saw: the gate's refusal, Envoy's local reply,
// passing the call filters' response side. The gate recorded the call.
func gateRefusal(st *streamState, req *extprocv3.ProcessingRequest) bool {
	if !st.override || st.alias != "" {
		return false
	}
	switch req.Request.(type) {
	case *extprocv3.ProcessingRequest_ResponseHeaders, *extprocv3.ProcessingRequest_ResponseBody, *extprocv3.ProcessingRequest_ResponseTrailers:
		return true
	}
	return false
}

// passOn is the answer that passes req on unchanged, unobserved (a full
// duplex stream forwards only what comes back: a body is sent back whole).
func passOn(req *extprocv3.ProcessingRequest) *extprocv3.ProcessingResponse {
	switch v := req.Request.(type) {
	case *extprocv3.ProcessingRequest_ResponseHeaders:
		return continueResponseHeaders()
	case *extprocv3.ProcessingRequest_ResponseBody:
		return bodyResponse(false, v.ResponseBody.GetBody(), v.ResponseBody.GetEndOfStream())
	case *extprocv3.ProcessingRequest_ResponseTrailers:
		return continueResponseTrailers()
	}
	return continueRequestHeaders()
}

// namedTwice reports whether the request names its org (the header
// override.NamedOrg reads) more than once with different values, and the
// values.
func namedTwice(host string, h *extprocv3.HttpHeaders) (string, bool) {
	name := namedOrgHeader(host)
	if override.NamedOrg(host, map[string]string{name: "x"}) == "" {
		return "", false // the provider's requests name no org
	}
	var seen []string
	for _, hv := range h.GetHeaders().GetHeaders() {
		if !strings.EqualFold(hv.GetKey(), name) {
			continue
		}
		v := hv.GetValue()
		if v == "" {
			v = string(hv.GetRawValue())
		}
		if v = strings.TrimSpace(v); !slices.Contains(seen, v) {
			seen = append(seen, v)
		}
	}
	return strings.Join(seen, ","), len(seen) > 1
}
