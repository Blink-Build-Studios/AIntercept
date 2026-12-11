// Package events defines the observation event model, the pluggable sink
// interface, and redaction rules shared by the observer.
//
// Design notes (v0, but forward-looking per project constraints):
//   - Events are self-contained and keyed by a correlation ID so that any
//     observer instance can process any stream without sticky routing. No
//     cross-request or cross-instance state is implied by this model.
//   - A Sink is where processed events go. v0 ships StdoutSink; a future S3
//     (or other durable) sink implements the same interface with no change to
//     the hot path.
package events

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Phase is the lifecycle point an event describes.
type Phase string

const (
	PhaseRequestHeaders    Phase = "request_headers"
	PhaseRequestBodyChunk  Phase = "request_body_chunk"
	PhaseResponseHeaders   Phase = "response_headers"
	PhaseResponseBodyChunk Phase = "response_body_chunk"
	PhaseComplete          Phase = "complete"
	PhaseDisconnect        Phase = "disconnect"
	// PhaseWSTurnStart is a WebSocket model turn's start (its response.create),
	// so a turn still streaming can be shown; its complete row ends it.
	PhaseWSTurnStart Phase = "ws_turn_start"
	// PhaseVerdict records one verdict a customer's Interceptor returned
	// (applied in enforce mode, recorded only in observe mode).
	PhaseVerdict Phase = "verdict"
	// PhaseCredential records who a credential belongs to, as the observer
	// learned it (internal/identity): its own row, no call's.
	PhaseCredential Phase = "credential"
)

// How an HTTP call ended (Event.End), as the observer can tell from its
// ext_proc stream and Envoy's response code details:
//   - EndComplete: its response reached its end (Envoy's answer included, when
//     it answered for another reason than below);
//   - EndClientReset: its stream ended before its response did, or before any
//     response, with no reason of Envoy's own: the client went away. Mid-body,
//     an upstream that resets looks the same here; Envoy's access log line
//     (its response flags) tells them apart;
//   - EndUpstreamReset: Envoy answered because the upstream reset or refused
//     the connection (upstream_reset_*);
//   - EndTimeout: Envoy answered because a timeout ran out (response_timeout,
//     stream_idle_timeout, …).
const (
	EndComplete      = "complete"
	EndClientReset   = "client_reset"
	EndUpstreamReset = "upstream_reset"
	EndTimeout       = "timeout"
)

// Direction indicates which half of the transaction an event belongs to.
type Direction string

const (
	DirInbound  Direction = "inbound"  // client -> upstream (request)
	DirOutbound Direction = "outbound" // upstream -> client (response)
)

// Event is one observation. It is intentionally flat and JSON-serializable so a
// downstream sink (stdout now, S3 later) can persist it without reshaping.
type Event struct {
	// CorrelationID ties all events of a single HTTP transaction together. It is
	// stable for the life of one ext_proc stream.
	CorrelationID string `json:"correlation_id"`
	// Seq orders events within a transaction on a single observer instance.
	Seq         uint64    `json:"seq"`
	TimestampNS int64     `json:"timestamp_ns"`
	Phase       Phase     `json:"phase"`
	Direction   Direction `json:"direction,omitempty"`

	Host   string `json:"host,omitempty"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Status int    `json:"status,omitempty"`

	// KeyHash is a salted, irreversible hash of the caller's API key
	// (Authorization / x-api-key), computed at capture time so usage can be
	// attributed to a stable pseudonymous identity WITHOUT ever storing the key.
	// Empty when no auth header was present. Only set on inbound request-header
	// events. See HashAPIKey.
	KeyHash string `json:"key_hash,omitempty"`
	// KeyHint is a non-secret, human-eyeball fragment of the key — first N and
	// last M characters with the middle masked, e.g. "sk-ant…a3f9" — so rows are
	// visually distinguishable in a UI without exposing the key. The masked
	// middle guarantees it's never enough to reconstruct the secret. Paired with
	// KeyHash (the stable join key). See KeyHint.
	KeyHint string `json:"key_hint,omitempty"`
	// IP is the caller's source IP: the downstream peer address Envoy observed
	// (the original client when the load balancer preserves it, e.g. via PROXY
	// protocol), or an operator-trusted header. See ClientIP. Set on inbound
	// request-header and complete events.
	IP string `json:"ip,omitempty"`
	// ProviderOrgID is the organization the provider says served the request,
	// from its response headers (see ProviderOrgID). Compared downstream with
	// the company's own org IDs to tell corporate from personal accounts. Set
	// on complete events.
	ProviderOrgID string `json:"provider_org_id,omitempty"`
	// Synthetic marks the observer's own health-probe traffic (see
	// probe.MarkerHeader). It is recorded like any request, never dropped, so
	// dashboards exclude it with a filter rather than it vanishing.
	Synthetic bool `json:"synthetic,omitempty"`

	// Headers are included redacted-by-default (see Redact). Sensitive headers
	// are replaced with a marker, never the value.
	Headers map[string]string `json:"headers,omitempty"`

	// On the complete row (HTTP): when the request and response headers arrived
	// (Unix ns, the timestamps of those header rows) and the body sizes in bytes
	// as sent on the wire, so one row describes the whole call.
	RequestStartNS  int64 `json:"request_start_ns,omitempty"`
	ResponseStartNS int64 `json:"response_start_ns,omitempty"`
	RequestBytes    int   `json:"request_bytes,omitempty"`
	ResponseBytes   int   `json:"response_bytes,omitempty"`

	// Bytes is the size of the body chunk this event represents.
	Bytes int `json:"bytes,omitempty"`
	// BodyPreview is populated ONLY when DEV_LOG_BODIES is enabled and then only
	// up to a strict byte cap. Empty by default. Safe-ish for stdout.
	BodyPreview string `json:"body_preview,omitempty"`
	// BodyB64 is the COMPLETE body chunk as base64 of the RAW wire bytes —
	// binary-safe, so gzip/brotli/zstd-compressed response bodies survive
	// losslessly (unlike a UTF-8 string, which mangles non-UTF-8 bytes). This is
	// the authoritative capture field. Populated only in full interception mode
	// (INTERCEPTION_MODE=full) and routed only to the full-interception sinks
	// (stripped from stdout and the content-free stream by ForStdout). The
	// extractor base64-decodes, then decompresses per the response's
	// content-encoding.
	BodyB64 string `json:"body_b64,omitempty"`

	// Model is the model name parsed from the request body (plaintext JSON).
	// Set on the complete event. Enables model-usage + cost views.
	Model string `json:"model,omitempty"`
	// ToolsAvailable is the declared tool catalog from the request (content-free:
	// names + server/tool/kind only). Powers "which MCP servers/tools are in
	// use". Set on the complete event.
	ToolsAvailable []ToolRef `json:"tools_available,omitempty"`
	// ToolCalls is the per-tool call-count rollup from the conversation history
	// (content-free). Powers tool-usage counts. Set on the complete event.
	ToolCalls []ToolCallCount `json:"tool_calls,omitempty"`
	// ToolUses are the tools the model invoked in THIS response, with counts,
	// read from the response itself (see ToolUsesFromResponseBody). Unlike
	// ToolCalls it needs no conversation history in the request, and each call
	// is counted once. Both are kept: ToolCalls for clients that send history,
	// ToolUses for every client.
	ToolUses []ToolCallCount `json:"tool_uses,omitempty"`

	// Content-free request/response metadata (see RequestMeta, ResponseMeta).
	// MessageID / PreviousMessageID chain the turns of a threaded conversation.
	MessageID         string `json:"message_id,omitempty"`
	PreviousMessageID string `json:"previous_message_id,omitempty"`
	ThreadType        string `json:"thread_type,omitempty"`
	Stream            bool   `json:"stream,omitempty"`
	MaxTokens         int    `json:"max_tokens,omitempty"`
	Effort            string `json:"effort,omitempty"`
	ThinkingType      string `json:"thinking_type,omitempty"`
	StopReason        string `json:"stop_reason,omitempty"`
	ServiceTier       string `json:"service_tier,omitempty"`
	InferenceGeo      string `json:"inference_geo,omitempty"`
	Speed             string `json:"speed,omitempty"`
	// Client holds allowlisted request header values identifying the client,
	// session and agent (clientHeaders); Provider holds allowlisted response
	// header values (providerHeaders). Set on complete events, so a row carries
	// them without joining the header events, which still record all headers.
	Client   map[string]string `json:"client,omitempty"`
	Provider map[string]string `json:"provider,omitempty"`

	// Identity the client reports in metadata.user_id (see ParseClientUserID):
	// the raw value, and its device / account / session parts when recognized.
	UserID      string `json:"user_id,omitempty"`
	DeviceID    string `json:"device_id,omitempty"`
	AccountUUID string `json:"account_uuid,omitempty"`
	SessionID   string `json:"session_id,omitempty"`

	// WebChat is a consumer chat app's turn or upload context (ChatGPT web,
	// claude.ai); see applyWebChat.
	WebChat *WebChat `json:"web_chat,omitempty"`

	// Auth is the caller's identity from a JWT bearer token's claims (email,
	// user/account ids, plan), when the request carried one. See
	// AuthIdentityFromHeaders.
	Auth *AuthIdentity `json:"auth,omitempty"`

	// Transport is "websocket" for rows from an upgraded WebSocket connection
	// (each model turn on it, and the connection summary); empty for HTTP.
	Transport string `json:"transport,omitempty"`
	// WSTurn numbers a model turn within its WebSocket connection (from 1);
	// correlation_id is the connection.
	WSTurn int `json:"ws_turn,omitempty"`
	// WebSocket summarizes a WebSocket connection (PhaseWSConnection rows).
	WebSocket *WSConnection `json:"websocket,omitempty"`

	// Prewarm marks a model request sent only to warm a connection or cache
	// (Codex response.create with generate:false); no output is produced.
	Prewarm bool `json:"prewarm,omitempty"`
	// Attachments counts images and files sent with a model request (inline
	// base64 or by reference); see AttachmentsFromRequestBody.
	Attachments *Attachments `json:"attachments,omitempty"`
	// WebSearch summarizes a web-search call (Codex /backend-api/codex/alpha/search).
	WebSearch *WebSearch `json:"web_search,omitempty"`

	// ClientMetadata is a client's own per-request metadata, decoded (Codex's
	// x-codex-turn-metadata: installation/session/thread/turn ids, sandbox
	// mode, workspaces, trigger, …). Kept in full in experimentation mode.
	ClientMetadata map[string]any `json:"client_metadata,omitempty"`
	// MCP is set when the transaction was an MCP-over-HTTP (JSON-RPC) call.
	MCP *MCPCall `json:"mcp,omitempty"`

	// ClientEvent is set on PhaseClientEvent rows: one event from a client's
	// own analytics batch (see ClientEventsFromRequest).
	ClientEvent *ClientEvent `json:"client_event,omitempty"`
	// Verdict is set on PhaseVerdict rows.
	Verdict *Verdict `json:"verdict,omitempty"`
	// Credential is set on PhaseCredential rows, with the credential's
	// KeyHash and KeyHint (and, for a lookup, the account in Auth).
	Credential *Credential `json:"credential,omitempty"`
	// InterceptMode is "enforce" when the call went through the enforcing
	// ext_proc filter (a customer Interceptor could act on it); "" otherwise.
	InterceptMode string `json:"intercept_mode,omitempty"`
	// Alias is the override-mode alias host the call arrived through (its
	// Host is the alias's upstream); OrgCheck the org gate's verdict
	// (override.Check*). Both empty for transparent interception
	// (docs/OVERRIDE.md). Set on request-header, complete, WebSocket and
	// disconnect rows.
	Alias    string `json:"alias,omitempty"`
	OrgCheck string `json:"org_check,omitempty"`
	// EnvoyID is the id Envoy generated for the request (its set_filter_state
	// filter's %UNIQUE_ID%, sent as a request attribute; never a header, so
	// it never reaches the upstream). Envoy's access-log line for the request
	// carries the same id, so the line joins to the call (docs/MCP.md,
	// envoy_log, trace_call). Set on request-header, complete, WebSocket and
	// disconnect rows.
	EnvoyID string `json:"envoy_id,omitempty"`
	// CredentialConflict is "multiple_credentials" when the request carried
	// more than one credential (two sources, or one repeated with different
	// values; CredentialConflict): its key hash names the one its provider
	// authenticates with, which the provider may not. Set on request-header,
	// complete, WebSocket and disconnect rows.
	CredentialConflict string `json:"credential_conflict,omitempty"`
	// clientEvents are parsed from an analytics request during deferred
	// extraction; the processor fans each out as its own row.
	clientEvents []ClientEvent
	// Token counts parsed from the response `usage` block, content discarded.
	// Set on the complete event when the response carried usage. This is how we
	// track tokens/cost WITHOUT storing prompt/response content.
	InputTokens      int `json:"input_tokens,omitempty"`
	OutputTokens     int `json:"output_tokens,omitempty"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`

	// SchemaFingerprint is populated ONLY on dedicated schema-sample events (see
	// SampleIfUnrecognized) — never on normal telemetry. It is a structure-only
	// description of a transaction our extractors did not fully recognize, and is
	// content-free by construction (no scalar values, no header secrets), so it
	// survives WithoutContent and is safe for any durable/shared sink.
	SchemaFingerprint *SchemaFingerprint `json:"schema_fingerprint,omitempty"`

	EndOfStream bool   `json:"end_of_stream,omitempty"`
	Error       string `json:"error,omitempty"`
	// End is how an HTTP call ended, on the row that ends it (its complete,
	// else its disconnect): EndComplete, EndClientReset, EndUpstreamReset or
	// EndTimeout (docs/PIPELINE.md §2.1, "How a call ended").
	End string `json:"end,omitempty"`
	// ObserverInstance identifies which replica produced the event (useful once
	// many replicas fan into one S3 bucket).
	ObserverInstance string `json:"observer_instance,omitempty"`

	// ── Deferred-extraction carriers (unexported → NEVER serialized to any sink).
	// The ext_proc serving goroutine attaches the buffered request/response bodies
	// here on the complete event and returns immediately; the Processor's drain
	// goroutine calls ExtractDeferred to parse model/tokens/tools OFF the hot path,
	// then clears these. This keeps the ~tens-of-ms JSON parse off the proxied
	// request path. Content never leaves the process.
	rawReq       []byte
	rawResp      []byte
	respEncoding string
	reqHeaders   map[string]string
	respHeaders  map[string]string
	deferExtract bool
	// reqOptions and respOptions are the settings the request asked for and
	// the response reports serving (RequestOptions, ResponseOptions): for the
	// Interceptor's record, never written to a row.
	reqOptions, respOptions []Option
	// held is the bytes of buffered body this event carries, charged to the
	// observer's memory budget until the processor has extracted from them.
	held int64
	// decoded is what its bodies decoded to, charged to the decode budget
	// until the processor is done with the event (ExtractDeferred).
	decoded int64
	// wsMsgs are a WebSocket connection's messages kept for its schema
	// sample (PhaseWSConnection; AttachWSMessages).
	wsMsgs []WSMessageSample
}

// Hold records that the event now owns n bytes charged to the memory budget;
// the processor releases them once it's done with the event.
func (e *Event) Hold(n int64) { e.held += n }

// Held is the bytes the event owns in the memory budget.
func (e *Event) Held() int64 { return e.held }

// AttachBodies stores the buffered request/response bodies (and the response
// headers, redacted) on the event for deferred (off-hot-path) extraction of
// model/tokens/tools and for unrecognized-shape fingerprinting by the drain
// goroutine. All are held in unexported fields and are never serialized onto a
// normal telemetry event — the fingerprinter copies only structure out of them.
func (e *Event) AttachBodies(req, resp []byte, respEncoding string, respHeaders map[string]string) {
	e.rawReq = req
	e.rawResp = resp
	e.respEncoding = respEncoding
	e.respHeaders = respHeaders
	e.deferExtract = true
}

// AttachWSMessages stores a WebSocket connection's sampled messages on its
// PhaseWSConnection row, for the schema sample (SampleWebSocket). Like the
// bodies, they're never serialized; the fingerprinter keeps only structure.
func (e *Event) AttachWSMessages(ms []WSMessageSample) { e.wsMsgs = ms }

// RequestOptions are the provider settings the call's request asked for,
// read per API (after extraction).
func (e *Event) RequestOptions() []Option { return e.reqOptions }

// ResponseOptions are the settings its response reports serving it with.
func (e *Event) ResponseOptions() []Option { return e.respOptions }

// AttachRequestHeaders stores the redacted request headers on the unexported
// carrier for unrecognized-shape fingerprinting. They are never serialized onto
// the normal telemetry event — only the fingerprinter reads them.
func (e *Event) AttachRequestHeaders(reqHeaders map[string]string) {
	e.reqHeaders = reqHeaders
}

// ExtractDeferred performs the model/usage/tool parse from the attached bodies
// (if any), stamps the results onto the event, and clears the raw buffers. It is
// meant to run on the processor's drain goroutine, not the request path. A
// no-op when no bodies were attached.
func (e *Event) ExtractDeferred() {
	if !e.deferExtract {
		return
	}
	// Decode a compressed request body (Codex sends zstd) once, so every
	// request-side extractor and the shape fingerprinter read plain JSON.
	// Decoded bodies stay charged to the decode budget until the processor
	// is done with the event (e.decoded); one the budget cut short reads as
	// a truncated body.
	if enc := headerValue(e.reqHeaders, "content-encoding"); enc != "" && len(e.rawReq) > 0 {
		if plain, _, charged, err := decodeHeld(e.rawReq, enc); err == nil {
			e.rawReq = plain
			e.decoded += charged
		}
	}
	// Decode the response once for every extractor below (each would
	// otherwise decompress it again). The raw body and its encoding stay for
	// the shape fingerprinter.
	resp, respEnc := e.rawResp, e.respEncoding
	if respEnc != "" && len(resp) > 0 && decodable(respEnc) {
		if plain, _, charged, err := decodeHeld(resp, respEnc); err == nil {
			resp, respEnc = plain, ""
			e.decoded += charged
		}
	}
	if len(e.rawReq) > 0 {
		if e.Model == "" {
			e.Model = ModelFromRequestBody(e.rawReq)
		}
		if avail, calls := ToolsFromRequestBody(e.rawReq); avail != nil || calls != nil {
			e.ToolsAvailable = avail
			e.ToolCalls = calls
		}
		rm := RequestMetaFromBody(e.rawReq)
		e.Prewarm = rm.Prewarm
		e.Attachments = AttachmentsFromRequestBody(e.rawReq)
		e.WebSearch = WebSearchFromBodies(e.Path, e.rawReq, resp, respEnc)
		e.Stream, e.MaxTokens, e.Effort, e.ThinkingType = rm.Stream, rm.MaxTokens, rm.Effort, rm.ThinkingType
		e.ThreadType, e.PreviousMessageID = rm.ThreadType, rm.PreviousMessageID
		e.UserID, e.DeviceID, e.AccountUUID, e.SessionID = rm.UserID.Raw, rm.UserID.DeviceID, rm.UserID.AccountUUID, rm.UserID.SessionID
		e.clientEvents = ClientEventsFromRequest(e.Host, e.Path, e.rawReq, "")
		e.MCP = MCPFromBodies(e.rawReq, resp, respEnc)
		e.reqOptions = rm.Options(APIOf(e.Host, e.Path))
	}
	// Codex identity: per-turn metadata (installation → device, session) and
	// the ChatGPT account header.
	if md := codexTurnMetadata(headerValue(e.reqHeaders, "x-codex-turn-metadata"), e.rawReq); md != nil {
		e.ClientMetadata = md
		str := func(k string) string { s, _ := md[k].(string); return s }
		if e.SessionID == "" {
			e.SessionID = str("session_id")
		}
		if e.DeviceID == "" {
			e.DeviceID = str("installation_id")
		}
	}
	if e.AccountUUID == "" {
		e.AccountUUID = headerValue(e.reqHeaders, "chatgpt-account-id")
	}
	e.Client = pickHeaders(e.reqHeaders, clientHeaders)
	e.Provider = pickHeaders(e.respHeaders, providerHeaders)
	// Over a WebSocket, what HTTP sends as response headers arrives in-band
	// (Codex: codex.rate_limits, codex.response.metadata).
	if e.Transport == TransportWebSocket && len(resp) > 0 {
		for k, v := range inBandProviderMeta(resp) {
			if e.Provider == nil {
				e.Provider = map[string]string{}
			}
			if _, set := e.Provider[k]; !set {
				e.Provider[k] = v
			}
		}
	}
	// Gemini carries the model in the URL path, not the body; fall back to it.
	if e.Model == "" {
		e.Model = ModelFromPath(e.Path)
	}
	// Claude Code's account endpoints name the signed-in person (the only traffic that does).
	if id := AccountFromResponse(e.Path, resp, respEnc); id != nil {
		if e.Auth == nil {
			e.Auth = id
		} else {
			e.Auth.AccountID = firstNonEmpty(e.Auth.AccountID, id.AccountID)
			e.Auth.Email = firstNonEmpty(e.Auth.Email, id.Email)
			e.Auth.Name = firstNonEmpty(e.Auth.Name, id.Name)
			e.Auth.Org = firstNonEmpty(e.Auth.Org, id.Org)
		}
	}
	if len(resp) > 0 {
		e.ToolUses = ToolUsesFromResponseBody(resp, respEnc)
		pm := ResponseMetaFromBody(resp, respEnc)
		// The response names the model and effort when the request didn't
		// yield them.
		if e.Model == "" {
			e.Model = pm.Model
		}
		if e.Effort == "" {
			e.Effort = pm.Effort
		}
		e.MessageID, e.StopReason = pm.MessageID, pm.StopReason
		e.ServiceTier, e.InferenceGeo, e.Speed = pm.ServiceTier, pm.InferenceGeo, pm.Speed
		e.respOptions = pm.Options(APIOf(e.Host, e.Path))
		if u, ok := UsageFromResponseBody(resp, respEnc); ok {
			e.InputTokens = u.InputTokens
			e.OutputTokens = u.OutputTokens
			e.CacheReadTokens = u.CacheReadTokens
			e.CacheWriteTokens = u.CacheWriteTokens
			e.ReasoningTokens = u.ReasoningTokens
		}
	}
	// A rejected call says why: the provider's error, unless the call already
	// has its own (a denial, a disconnect).
	if e.Status >= 400 && e.Error == "" && len(resp) > 0 && respEnc == "" {
		e.Error = APIError(resp)
	}
	// Consumer chat apps: runs last so the model that served a ChatGPT turn
	// replaces the "auto" its request named.
	e.applyWebChat(e.Path, e.rawReq, resp, respEnc)
}

// clearBuffers drops the raw body/header buffers after deferred extraction and
// any shape fingerprinting are done. Content never leaves the process.
func (e *Event) clearBuffers() {
	e.rawReq = nil
	e.rawResp = nil
	e.reqHeaders = nil
	e.respHeaders = nil
	e.clientEvents = nil
	e.wsMsgs = nil
	e.deferExtract = false
}

// SampleIfUnrecognized runs AFTER ExtractDeferred, while the raw buffers are
// still attached. If our extractors did not fully recognize the transaction (we
// failed to pull a model AND any usage), it returns a dedicated schema-sample
// Event carrying a structure-only fingerprint of the bodies/headers, plus ok=
// true. It returns ok=false (and a zero Event) when the transaction was fully
// recognized or nothing was captured. It never copies prompt/response content.
//
// The returned event is a self-contained record (not the original transaction):
// it carries the correlation id, routing metadata, and the fingerprint, and is
// meant for a separate schema-sample sink.
func (e *Event) SampleIfUnrecognized() (Event, bool) {
	if !e.deferExtract || (e.Phase != PhaseComplete && e.Phase != PhaseWSConnection) {
		return Event{}, false
	}
	// A WebSocket connection is sampled by its messages (SampleWebSocket
	// chose it); a connection row without them is not a transaction.
	if e.Phase == PhaseWSConnection && len(e.wsMsgs) == 0 {
		return Event{}, false
	}
	reason := "websocket"
	if e.Phase == PhaseComplete {
		reason = e.recognitionGap()
	}
	if reason == "" {
		return Event{}, false
	}
	fp := buildSchemaFingerprint(e, reason)
	if fp == nil {
		return Event{}, false
	}
	// The endpoint catalog places it: an ignored endpoint at a reviewed shape
	// isn't sampled; everything else is, labelled with its list.
	status, ep, keep := ClassifySample(e.Host, e.Method, e.Path, fp)
	if !keep {
		return Event{}, false
	}
	fp.Status, fp.Shape = status, ShapeOf(fp)
	if ep != nil {
		fp.CatalogID, fp.Channel = ep.ID, ep.Channel
	}
	return Event{
		CorrelationID:     e.CorrelationID,
		Seq:               e.Seq,
		TimestampNS:       e.TimestampNS,
		Phase:             PhaseComplete,
		Host:              e.Host,
		Method:            e.Method,
		Path:              e.Path,
		Status:            e.Status,
		Transport:         e.Transport,
		KeyHash:           e.KeyHash,
		KeyHint:           e.KeyHint,
		Model:             e.Model, // may be set even when usage missed, and vice-versa
		ObserverInstance:  e.ObserverInstance,
		SchemaFingerprint: fp,
	}, true
}

// orgIDHeaders are response headers in which providers report the
// organization a request was billed to, in order of preference.
var orgIDHeaders = []string{
	"anthropic-organization-id", // Anthropic API
	// Not OpenAI's openai-organization: it names the org (a slug), not its
	// ID. OpenAI org IDs come from the identity lookup (/v1/me).
}

// ProviderOrgID returns the provider-reported organization ID from response
// headers, or "" when none is present. The ID is an identifier, not a secret.
func ProviderOrgID(respHdrs map[string]string) string {
	for _, name := range orgIDHeaders {
		for k, v := range respHdrs {
			if strings.EqualFold(k, name) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// sensitiveHeaders are never logged in the clear, even with DEV_LOG_BODIES.
var sensitiveHeaders = map[string]struct{}{
	"authorization":       {},
	"proxy-authorization": {},
	"x-api-key":           {},
	"api-key":             {},
	"cookie":              {},
	"set-cookie":          {},
	"x-auth-token":        {},
	// Gemini (generativelanguage.googleapis.com) API key header.
	"x-goog-api-key": {},
	// ChatGPT web's per-turn anti-abuse and routing tokens: short-lived, but
	// replayable bearer-like values.
	"openai-sentinel-chat-requirements-token": {},
	"openai-sentinel-proof-token":             {},
	"openai-sentinel-turnstile-token":         {},
	"x-conduit-token":                         {},
	// A Claude Code cloud session worker's session ticket, sent beside its
	// bearer token: replayable like one.
	"x-ccr-ticket-session": {},
}

const redactedMarker = "<redacted>"

// RedactHeaders returns a copy of hdrs with sensitive values replaced by a
// marker. The header name is preserved so its presence is still observable.
func RedactHeaders(hdrs map[string]string) map[string]string {
	if hdrs == nil {
		return nil
	}
	out := make(map[string]string, len(hdrs))
	for k, v := range hdrs {
		if _, bad := sensitiveHeaders[strings.ToLower(k)]; bad {
			out[k] = redactedMarker
			continue
		}
		// The request path can carry a credential in its query string
		// (Gemini's `?key=`), so it gets the same treatment as a header.
		if k == ":path" {
			out[k] = RedactPath(v)
			continue
		}
		out[k] = v
	}
	return out
}

// sensitiveQueryParams name query-string parameters that carry credentials.
// Matching is case-insensitive. `key` is the Gemini API's documented form
// (`...:generateContent?key=<API_KEY>`); the rest are common equivalents.
var sensitiveQueryParams = map[string]struct{}{
	"key":          {},
	"api_key":      {},
	"apikey":       {},
	"access_token": {},
}

// RedactPath returns p with the values of credential-bearing query parameters
// replaced by the redaction marker. Everything else, including parameter order
// and encoding, is left exactly as received, so the path stays useful for
// endpoint and model extraction. A path without a query is returned unchanged.
func RedactPath(p string) string {
	q := strings.IndexByte(p, '?')
	if q < 0 {
		return p
	}
	base, query := p[:q], p[q+1:]
	frag := ""
	if h := strings.IndexByte(query, '#'); h >= 0 {
		query, frag = query[:h], query[h:]
	}
	parts := strings.Split(query, "&")
	changed := false
	for i, part := range parts {
		name, _, hasValue := strings.Cut(part, "=")
		if !hasValue {
			continue
		}
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if _, bad := sensitiveQueryParams[strings.ToLower(name)]; bad {
			parts[i] = part[:strings.IndexByte(part, '=')+1] + redactedMarker
			changed = true
		}
	}
	if !changed {
		return p
	}
	return base + "?" + strings.Join(parts, "&") + frag
}

// IsSensitiveHeader reports whether a header name must never be logged in clear.
func IsSensitiveHeader(name string) bool {
	_, bad := sensitiveHeaders[strings.ToLower(name)]
	return bad
}

// HashAPIKey returns a salted, irreversible identifier for an API key extracted
// from request headers, or "" if no recognizable key is present. The real key is
// NEVER returned or stored — only sha256(salt || key), hex-truncated to 16 bytes
// (32 hex chars), which is plenty to avoid collisions while staying compact.
//
// The salt is a per-deployment server secret: it makes the hash stable within a
// deployment (so the same key always maps to the same identity) while preventing
// cross-deployment correlation and offline dictionary attacks against known keys.
// An empty salt still produces a usable (if un-salted) hash.
//
// Recognized sources: `authorization: Bearer <key>` (OpenAI/Anthropic SDKs),
// `x-api-key: <key>` (Anthropic), `api-key: <key>` (Azure), `x-goog-api-key:
// <key>` and `?key=<key>` on the path (Gemini), a chat app's session cookie.
// When a request carries more than one, the one its provider authenticates
// with (credentialOrder); a blank one is never taken (readCredentials).
func HashAPIKey(hdrs map[string]string, salt string) string {
	key := extractAPIKey(hdrs)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256(append([]byte(salt), []byte(key)...))
	return hex.EncodeToString(sum[:16])
}

// KeyHint returns a non-secret, display-only fragment of the API key: the first
// `prefix` and last `suffix` characters with the middle masked by an ellipsis,
// e.g. KeyHint(hdrs, 6, 4) → "sk-ant…a3f9". Returns "" when no key is present.
//
// Safety: the masked middle means the fragment is never enough to reconstruct
// the key. To avoid leaking too much of a short key, if the key is not longer
// than prefix+suffix+1 the whole middle is masked to a fixed width instead of
// revealing the entire key.
func KeyHint(hdrs map[string]string, prefix, suffix int) string {
	key := extractAPIKey(hdrs)
	if key == "" {
		return ""
	}
	if prefix < 0 {
		prefix = 0
	}
	if suffix < 0 {
		suffix = 0
	}
	// Short key: don't reveal most of it — mask to a fixed stub.
	if len(key) <= prefix+suffix+1 {
		head := key
		if len(head) > 3 {
			head = head[:3]
		}
		return head + "…"
	}
	return key[:prefix] + "…" + key[len(key)-suffix:]
}

// Credential is what a pod learned about a credential (PhaseCredential
// rows; internal/identity's Learned): who it belongs to, or why that isn't
// known (handoff §11U). Rows from before the outcome name an account only.
type Credential struct {
	// AccountID is the person's account; "" when the outcome names none.
	AccountID string `json:"account_id"`
	// Source is how it was learned: "lookup" (the provider's account
	// endpoint, asked with the credential), "observed" (the provider's
	// account response to a call made with it), or "" (no lookup).
	Source string `json:"source"`
	// Outcome is the lookup's (identity.Outcome*); HTTPStatus its error
	// status; Attempts its failed lookups in a row; NextNS when it's looked
	// up again.
	Outcome    string `json:"outcome,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Attempts   int    `json:"attempts,omitempty"`
	NextNS     int64  `json:"next_attempt_ns,omitempty"`
	// Type is the credential's type (identity.Learned.Type), Provider the
	// company serving Host, Client the User-Agent's product and version.
	Type     string `json:"credential_type,omitempty"`
	Provider string `json:"provider,omitempty"`
	Host     string `json:"host,omitempty"`
	Client   string `json:"client,omitempty"`
	// OrgID and Org are the owner's organization, on success only.
	OrgID string `json:"org_id,omitempty"`
	Org   string `json:"org,omitempty"`
	// ServiceAccount marks a key that belongs to a service, not a person.
	ServiceAccount bool `json:"service_account,omitempty"`
	// TokenKind is the token's type marker, its leading non-secret segments
	// ("sk-ant-admin01"; identity's tokenKind): what an other is.
	TokenKind string `json:"token_kind,omitempty"`
}

// APIKey is the raw credential a request carries (the one key_hash hashes),
// or "": the one its provider authenticates with (credentialOrder), the
// provider by the request's :authority (or Host). For identity lookups only
// (internal/identity): never stored.
func APIKey(hdrs map[string]string) string { return extractAPIKey(hdrs) }

// APIKeyAt is APIKey for a request to host, whatever its headers name.
func APIKeyAt(host string, hdrs map[string]string) string {
	return readCredentials(mapPairs(hdrs)).pick(host)
}

// extractAPIKey is APIKey: the request's credential, read from its headers as
// CredentialConflict reads them (readCredentials).
func extractAPIKey(hdrs map[string]string) string {
	host := ""
	for _, name := range []string{":authority", "host"} {
		for k, v := range hdrs {
			if host == "" && strings.EqualFold(k, name) {
				host = v
			}
		}
	}
	return APIKeyAt(host, hdrs)
}

// mapPairs are a header map's entries as pairs, in a fixed order (a map can
// hold one name in two cases).
func mapPairs(hdrs map[string]string) [][2]string {
	out := make([][2]string, 0, len(hdrs))
	for k, v := range hdrs {
		out = append(out, [2]string{k, v})
	}
	slices.SortFunc(out, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return out
}

// The credential sources a request can carry (credSet's keys).
const (
	srcAuthorization = "authorization"  // a bearer token (its scheme cut off)
	srcXAPIKey       = "x-api-key"      // Anthropic's API key
	srcAPIKey        = "api-key"        // Azure's
	srcGoogKey       = "x-goog-api-key" // Gemini's
	srcQuery         = "query"          // ?key= (Gemini), and the other credential query parameters
	srcCookie        = "cookie:"        // a session cookie, by its name
)

// credSet are the credentials a request carries: each source's distinct
// values, trimmed (Unicode white space, so a no-break space too), blank ones
// left out, in the order sent.
type credSet map[string][]string

// readCredentials reads the credentials in a request's headers as sent
// (repeats included, names in any case; Cookie headers are joined, since
// HTTP/2 splits them). Everything that reads a request's credential reads it
// here: the key hash, the identity lookup and CredentialConflict.
func readCredentials(pairs [][2]string) credSet {
	c := credSet{}
	add := func(source, v string) {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(c[source], v) {
			c[source] = append(c[source], v)
		}
	}
	var cookies []string
	for _, p := range pairs {
		name, v := strings.ToLower(p[0]), p[1]
		switch name {
		case srcAuthorization:
			// A "Bearer " / "Basic " scheme is cut off.
			if i := strings.IndexByte(v, ' '); i >= 0 {
				v = v[i+1:]
			}
			add(name, v)
		case srcXAPIKey, srcAPIKey, srcGoogKey:
			add(name, v)
		case ":path":
			// Gemini also accepts the key as `?key=` on the request path.
			for _, k := range queryAPIKeys(v) {
				add(srcQuery, k)
			}
		case "cookie":
			cookies = append(cookies, v)
		}
	}
	// Browser chat apps authenticate with a session cookie instead; hashing it
	// gives every request of a signed-in session one stable key_hash. A cookie
	// too large for one value may be split into chunks named "<name>.0",
	// "<name>.1", … (NextAuth does this); those are joined in order.
	var jar [][2]string
	for _, part := range strings.Split(strings.Join(cookies, ";"), ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			jar = append(jar, [2]string{k, v})
		}
	}
	for _, name := range sessionCookies {
		chunks := map[string]string{}
		for _, kv := range jar {
			if kv[0] == name {
				add(srcCookie+name, kv[1])
			} else if strings.HasPrefix(kv[0], name+".") {
				chunks[kv[0]] = kv[1]
			}
		}
		var joined strings.Builder
		for i := 0; ; i++ {
			v, ok := chunks[name+"."+strconv.Itoa(i)]
			if !ok {
				break
			}
			joined.WriteString(v)
		}
		if len(chunks) > 0 {
			add(srcCookie+name, cmp.Or(joined.String(), "chunked"))
		}
	}
	return c
}

// credentialOrder is the order a provider authenticates with the credentials
// a request carries, when it carries more than one (issue #150): Anthropic
// takes x-api-key before a bearer token, Gemini its key header, then the
// query's; the rest (OpenAI, ChatGPT, any other host) the bearer token. A
// session cookie is last everywhere: a browser sends one beside nothing else.
func credentialOrder(host string) []string {
	switch ProviderOf(host) {
	case ProviderAnthropic:
		return []string{srcXAPIKey, srcAuthorization, srcAPIKey, srcGoogKey, srcQuery}
	case ProviderGoogle:
		return []string{srcGoogKey, srcQuery, srcAuthorization, srcXAPIKey, srcAPIKey}
	}
	return []string{srcAuthorization, srcXAPIKey, srcAPIKey, srcGoogKey, srcQuery}
}

// pick is the credential a request to host authenticates with: the first
// source in the provider's order (credentialOrder) that carries one, its
// first value; else a session cookie's. "" when it carries none.
func (c credSet) pick(host string) string {
	for _, s := range credentialOrder(host) {
		if vs := c[s]; len(vs) > 0 {
			return vs[0]
		}
	}
	for _, name := range sessionCookies {
		if vs := c[srcCookie+name]; len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}

// multiple reports whether the request carries more than one credential: two
// sources, or one source with two values.
func (c credSet) multiple() bool {
	if len(c) > 1 {
		return true
	}
	for _, vs := range c {
		if len(vs) > 1 {
			return true
		}
	}
	return false
}

// sessionCookies are the cookies that carry a chat app's signed-in session.
var sessionCookies = []string{
	"sessionKey",                       // claude.ai
	"__Secure-next-auth.session-token", // chatgpt.com (when no bearer token is sent)
}

// ClientIP returns the caller's source IP. Each header in trustedHeaders is
// checked in order and the first one present wins (for a comma-separated list
// such as x-forwarded-for, its first entry, the original client). Otherwise
// it falls back to peer, the downstream address Envoy observed on the TCP
// connection ("ip:port" or a bare IP). Headers are only consulted when an
// operator names them: a client can set any header it likes, so trusting one
// by default would let a caller forge its own attribution.
func ClientIP(hdrs map[string]string, trustedHeaders []string, peer string) string {
	for _, name := range trustedHeaders {
		for k, v := range hdrs {
			if !strings.EqualFold(k, name) || v == "" {
				continue
			}
			if i := strings.IndexByte(v, ','); i >= 0 {
				v = v[:i]
			}
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return hostOnly(peer)
}

// hostOnly strips the port from an "ip:port" / "[v6]:port" address, returning
// bare IPs unchanged.
func hostOnly(addr string) string {
	addr = strings.TrimSpace(addr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// ForStdout returns a copy of the event safe to print to the terminal: the
// full-body capture field is removed so complete prompt/response content never
// reaches stdout or the Docker log buffer. The durable file sink receives the
// full event.
func (e Event) ForStdout() Event {
	e.BodyB64 = ""
	return e
}

// WithoutContent returns a copy with EVERY content-bearing field cleared — the
// full-body capture and the bounded preview. This is the view that must be used
// for any durable/network sink (S3/Spaces): decrypted prompt or response content
// must never leave the process through object storage, even a 256-byte preview.
func (e Event) WithoutContent() Event {
	e.BodyB64 = ""
	e.BodyPreview = ""
	return e
}

// headerValue returns a header's value by case-insensitive name, or "".
func headerValue(hdrs map[string]string, name string) string {
	for k, v := range hdrs {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// ClientEventRows returns one PhaseClientEvent row per analytics event parsed
// from this transaction, carrying the transaction's identity (correlation id,
// caller ip, key hash, client headers) so each row stands alone.
func (e *Event) ClientEventRows() []Event {
	rows := make([]Event, 0, len(e.clientEvents))
	for i := range e.clientEvents {
		ce := e.clientEvents[i]
		ce.Index = i + 1
		rows = append(rows, Event{
			CorrelationID:    e.CorrelationID,
			TimestampNS:      e.TimestampNS,
			Phase:            PhaseClientEvent,
			Host:             e.Host,
			Method:           e.Method,
			Path:             e.Path,
			Status:           e.Status,
			KeyHash:          e.KeyHash,
			KeyHint:          e.KeyHint,
			IP:               e.IP,
			ProviderOrgID:    e.ProviderOrgID,
			Synthetic:        e.Synthetic,
			Client:           e.Client,
			Auth:             e.Auth,
			ObserverInstance: e.ObserverInstance,
			ClientEvent:      &ce,
		})
	}
	return rows
}

// TransportWebSocket marks rows from an upgraded WebSocket connection.
const TransportWebSocket = "websocket"

// PhaseWSConnection is the one row summarizing a WebSocket connection, emitted
// when it closes.
const PhaseWSConnection Phase = "ws_connection"

// WSConnection summarizes a WebSocket connection.
type WSConnection struct {
	DurationMS   int64 `json:"duration_ms"`
	BytesUp      int   `json:"bytes_up"`   // client→server, on the wire
	BytesDown    int   `json:"bytes_down"` // server→client, on the wire
	MessagesUp   int   `json:"messages_up"`
	MessagesDown int   `json:"messages_down"`
	Turns        int   `json:"turns"`
	CloseCode    int   `json:"close_code,omitempty"`
	// TruncatedMessages counts messages over the size cap: skipped, or kept
	// only up to the cap (see wsframe.Message.Truncated).
	TruncatedMessages int  `json:"truncated_messages,omitempty"`
	Deflate           bool `json:"deflate,omitempty"`
	// Undecodable: a direction hit malformed input or a size cap; decoding
	// stopped there (traffic is never affected).
	Undecodable bool `json:"undecodable,omitempty"`
	// MessageTypes counts messages by "<direction>:<type>" (JSON "type").
	MessageTypes map[string]int `json:"message_types,omitempty"`
	Closed       bool           `json:"-"`
}

// Verdict is one decision a customer's Interceptor returned for a call.
type Verdict struct {
	// Callback is "call_start", "request", "reply" or "tool_call" ("message"
	// in rows from the removed contract v1).
	Callback string `json:"callback"`
	// Action: accept (annotated), replace, respond, hold (allow, drop or deny
	// in rows from the removed contract v1); or error (the Interceptor failed,
	// missed its deadline or gave an answer that can't be applied; Applied
	// then says whether the call was refused).
	Action      string            `json:"action"`
	Applied     bool              `json:"applied"`
	Mode        string            `json:"mode"`
	Reason      string            `json:"reason,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	// LatencyMS is how long the Interceptor took to answer.
	LatencyMS int64 `json:"latency_ms,omitempty"`
	// MessageID is the message a v2 answer is for ("" for the call; a tool
	// call's id).
	MessageID string `json:"message_id,omitempty"`
	// RespondMode is how an applied Respond was delivered: "synthesized" (the
	// call never went upstream, or a tool call's reply was ended with the
	// text) or "rewritten" (the request asked the model for the text).
	RespondMode string `json:"respond_mode,omitempty"`
}

// CredentialConflict is why a request's credential is ambiguous, or "": it
// carries more than one credential source (Authorization, x-api-key,
// api-key, x-goog-api-key, a `?key=` query, a session cookie), or one of them
// repeated with different values. The key hash names the one its provider
// authenticates with (credentialOrder), but a provider whose order isn't
// known for sure may take another. pairs are the request's headers as sent,
// repeats included, names in any case (readCredentials).
func CredentialConflict(pairs [][2]string) string {
	if readCredentials(pairs).multiple() {
		return "multiple_credentials"
	}
	return ""
}

// queryAPIKeys are every credential-bearing query parameter's value in a
// path.
func queryAPIKeys(p string) []string {
	q := strings.IndexByte(p, '?')
	if q < 0 {
		return nil
	}
	query := p[q+1:]
	if h := strings.IndexByte(query, '#'); h >= 0 {
		query = query[:h]
	}
	var out []string
	for _, part := range strings.Split(query, "&") {
		name, value, hasValue := strings.Cut(part, "=")
		if !hasValue || value == "" {
			continue
		}
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if _, bad := sensitiveQueryParams[strings.ToLower(name)]; bad {
			if decoded, err := url.QueryUnescape(value); err == nil {
				value = decoded
			}
			out = append(out, value)
		}
	}
	return out
}
