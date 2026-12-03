package events

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pbwire"
)

// ── Unrecognized-shape sampling ──────────────────────────────────────────────
//
// Premise (no heuristics): if a transaction flowed through the proxy and our
// extractors did NOT fully recognize it — we failed to pull BOTH a model and any
// token usage — we retain a STRUCTURAL FINGERPRINT of it so we can understand the
// shape later and extend coverage. We make no guess about whether the traffic
// "looks like" inference; the only question is whether WE understood it.
//
// The contract — the one line that matters — is: KEYS ARE KEPT, VALUES ARE
// SCRUBBED. A JSON body collapses to a schema-like skeleton where every object
// key is preserved verbatim (keys are the structure we want to read) and every
// scalar VALUE is replaced by its type (+ a coarse length bucket for strings).
// No string or number value is ever copied. We deliberately do NOT try to detect
// or redact "sensitive-looking" keys: that would mean heuristically guessing at
// content, which is exactly what we refuse to do. The operator's contract is the
// mirror image — do not put secrets in KEY position; values are where payloads
// live and values are always scrubbed.
//
//   - JSON bodies → skeleton: keys verbatim, scalar values → type (+ length
//     bucket). No value ever copied.
//   - Protobuf (gRPC, Connect, plain) → a field tree: field numbers and wire
//     types, strings and bytes by length bucket (schema_proto.go).
//   - SSE → a skeleton per event type; a WebSocket → per message type and
//     direction; a gRPC or Connect stream → per message.
//   - A JSON body cut at the buffer → its prefix's skeleton, marked truncated
//     (schema_json.go).
//   - Other bodies degrade to a byte classification (text / binary) + length.
//     Never the bytes themselves.
//   - Headers are value-dropped except a small allowlist of non-secret SDK/
//     version markers; the existing sensitive set never appears at all.
//
// This runs on the drain goroutine (off the request path) and is fail-open: a
// panic in fingerprinting is recovered and the sample is skipped. It can never
// affect the proxied request.

// maxFingerprintNodes caps how many JSON nodes a single body skeleton may
// contain, so a pathologically large/deep body can't blow up memory or produce
// an enormous sample. Traversal stops (marking truncation) once hit.
const maxFingerprintNodes = 2000

// maxFingerprintDepth caps recursion depth for the same reason.
const maxFingerprintDepth = 40

// SchemaFingerprint is the content-free structural description of a transaction
// we did not fully recognize. It is attached to a dedicated schema-sample Event
// (never to normal telemetry) and is safe to persist and share: it contains no
// prompt/response content, no header secrets, and no scalar values.
type SchemaFingerprint struct {
	// Reason records why the transaction was sampled (which extractor(s) missed),
	// e.g. "no_model", "no_usage", "no_model,no_usage".
	Reason string `json:"reason"`

	// Status is the report list the sample belongs to (catalog.go):
	// unrecognized, backlog, ignored_shape_changed or client_event. CatalogID
	// and Channel name its endpoint catalog entry, when it has one. Shape is
	// ShapeOf this fingerprint: its body kinds and key paths, hashed.
	Status    string `json:"status,omitempty"`
	CatalogID string `json:"catalog_id,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Shape     string `json:"shape,omitempty"`

	// Request / Response are the structural views. Either may be nil (e.g. no body
	// was captured for that half).
	Request *BodyShape `json:"request,omitempty"`
	// NewFields lists field paths a known client event carried that the
	// client-event registry doesn't (reason new_client_event_fields).
	NewFields []string   `json:"new_fields,omitempty"`
	Response  *BodyShape `json:"response,omitempty"`

	// RequestHeaderNames / ResponseHeaderNames list the header NAMES present
	// (lowercased, sorted), so we can see which SDK/markers were on the wire
	// without retaining any value. Sensitive header names are listed too (their
	// presence is structure); their values are never captured anywhere.
	RequestHeaderNames  []string `json:"request_header_names,omitempty"`
	ResponseHeaderNames []string `json:"response_header_names,omitempty"`

	// SafeHeaders carries the VALUES of a small allowlist of non-secret markers
	// (content-type, user-agent, SDK/version headers). These identify the client
	// and schema family and are not sensitive. Everything else is name-only.
	SafeHeaders map[string]string `json:"safe_headers,omitempty"`
}

// BodyShape is the structural view of one body (request or response).
type BodyShape struct {
	// ByteLen is the captured body length in bytes.
	ByteLen int `json:"byte_len"`
	// ContentEncoding is the declared encoding ("gzip", "br", "" …) as seen on the
	// wire, so we know whether Skeleton reflects decoded or raw bytes.
	ContentEncoding string `json:"content_encoding,omitempty"`
	// Kind classifies the body: "json", "protobuf", "sse", "ws", "binary",
	// "text", or "empty".
	Kind string `json:"kind"`
	// Framing is how a gRPC or Connect body frames its messages ("grpc",
	// "connect"); "" for one bare message or any other body.
	Framing string `json:"framing,omitempty"`
	// Skeleton is the structure of a single-message body: JSON's (scalars are
	// type strings; objects/arrays recurse) or a bare protobuf message's
	// field tree. nil for other bodies.
	Skeleton json.RawMessage `json:"skeleton,omitempty"`
	// Events (kind "sse") are a skeleton per event type: the event's name
	// (its event: line), else its data's "type", else "message". Each type
	// lists its distinct structures (variants), up to maxShapeVariants.
	Events map[string][]json.RawMessage `json:"events,omitempty"`
	// Messages are a stream's: a framed body's ("message", and Connect's
	// end-of-stream "end"), or a WebSocket's (kind "ws") by message type,
	// this half's direction. Distinct structures, as Events.
	Messages map[string][]json.RawMessage `json:"messages,omitempty"`
	// Truncated is true when the skeleton is partial: traversal hit the
	// node/depth cap, a type or variant cap, or the body was cut (at the
	// observer's buffer) mid-value.
	Truncated bool `json:"truncated,omitempty"`
}

// Caps on a stream's shape: event or message types, and distinct structures
// per type. Every variant kept also counts its nodes against
// maxFingerprintNodes, so one sample stays as big as one JSON skeleton.
const (
	maxShapeTypes    = 32
	maxShapeVariants = 8
)

// safeHeaderAllowlist are header names whose VALUES are non-secret and useful for
// identifying the client SDK / schema family. Lowercase. Values of any header NOT
// in this list are dropped (only the name is retained), and the sensitive set is
// never emitted regardless.
var safeHeaderAllowlist = map[string]struct{}{
	"content-type":                {},
	"accept":                      {},
	"user-agent":                  {},
	"anthropic-version":           {},
	"anthropic-beta":              {},
	"openai-version":              {},
	"openai-beta":                 {},
	"x-stainless-os":              {},
	"x-stainless-lang":            {},
	"x-stainless-package-version": {},
	"x-stainless-runtime":         {},
	"x-stainless-runtime-version": {},
	"x-stainless-arch":            {},
	"x-goog-api-client":           {},
	"content-encoding":            {},
	"transfer-encoding":           {},
}

// FullyRecognized reports whether our extractors understood the transaction: we
// pulled a model AND at least one token count. Anything short of that means the
// shape is (at least partly) unknown to us and should be sampled.
func (e Event) FullyRecognized() bool {
	return e.Model != "" && (e.InputTokens > 0 || e.OutputTokens > 0 || e.CacheReadTokens > 0 || e.CacheWriteTokens > 0)
}

// recognitionGap returns a comma-joined reason string naming which extractors
// missed, or "" if the transaction was fully recognized.
func (e Event) recognitionGap() string {
	// A client analytics batch, MCP call, web search or chat-app turn/upload
	// we parsed is recognized: it has no model call usage by nature (consumer
	// chat apps don't expose token counts).
	if len(e.clientEvents) > 0 || e.MCP != nil || e.WebSearch != nil || e.WebChat != nil {
		return ""
	}
	// A parsed account endpoint carries no model call: its parse is whether
	// it named the person.
	if ep := LookupEndpoint(e.Host, e.Method, e.Path); ep != nil && ep.Status == StatusParsed && ep.Channel == "account" {
		if e.Auth != nil && (e.Auth.Email != "" || e.Auth.AccountID != "") {
			return ""
		}
		return "no_account"
	}
	var misses []string
	if e.Model == "" {
		misses = append(misses, "no_model")
	}
	if e.InputTokens == 0 && e.OutputTokens == 0 && e.CacheReadTokens == 0 && e.CacheWriteTokens == 0 {
		misses = append(misses, "no_usage")
	}
	// A model call whose request carries no conversation or tool list in any
	// shape the tool extractor reads: model and usage were found, but tool
	// visibility is silently lost (e.g. a new request format).
	if e.Model != "" && lacksConversation(e.rawReq) {
		misses = append(misses, "no_conversation")
	} else if e.Model != "" && len(e.ToolsAvailable) == 0 && hasTopLevel(e.rawReq, "messages") && !hasTopLevel(e.rawReq, "tools") && usesTools(e.rawReq) {
		// The conversation uses tools (tool_use/tool_result blocks) but has no
		// tool catalog where we read it: tools are declared somewhere new.
		// A genuinely tool-less call (no such blocks) is not a gap.
		misses = append(misses, "no_tools")
	}
	// A model call the provider refused in its own error shape ({"error":…}):
	// a refusal has no usage or tools, and the error shapes have their own
	// corpus (TestErrorShapesMatchCorpus). Only a request we recognized as a
	// model call qualifies; an error from any other endpoint, or an error body
	// that is empty or not the provider's shape, is still sampled.
	if len(misses) > 0 && e.Model != "" && e.Status >= 400 && isProviderError(e.rawResp, e.respEncoding) {
		return ""
	}
	return strings.Join(misses, ",")
}

// conversationKeys are the top-level request keys that carry the conversation
// or tool catalog for the providers ToolsFromRequestBody understands
// (Anthropic/OpenAI chat: messages, tools; Gemini: contents; OpenAI Responses:
// input; legacy completions: prompt).
var conversationKeys = []string{"messages", "tools", "contents", "input", "prompt"}

// hasTopLevel reports whether a JSON object body has key at the top level.
func hasTopLevel(raw []byte, key string) bool {
	var top map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &top) != nil {
		return false
	}
	_, ok := top[key]
	return ok
}

// lacksConversation reports whether a JSON request body has none of
// conversationKeys at the top level. Non-JSON or empty bodies report false:
// they are not inference requests this check is about.
func lacksConversation(raw []byte) bool {
	var top map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &top) != nil {
		return false
	}
	for _, k := range conversationKeys {
		if _, ok := top[k]; ok {
			return false
		}
	}
	return true
}

// buildSchemaFingerprint builds the structural fingerprint from the raw buffers
// still attached to the event. It must be called BEFORE ExtractDeferred clears
// them. Returns nil if there is nothing to fingerprint. Fail-open: any panic is
// recovered and nil is returned.
func buildSchemaFingerprint(e *Event, reason string) (fp *SchemaFingerprint) {
	defer func() {
		if r := recover(); r != nil {
			fp = nil
		}
	}()
	fp = &SchemaFingerprint{
		Reason:              reason,
		RequestHeaderNames:  sortedHeaderNames(e.reqHeaders),
		SafeHeaders:         safeHeaderValues(e.reqHeaders),
		ResponseHeaderNames: sortedHeaderNames(e.respHeaders),
	}
	// Merge response safe headers into the same map (keyed by name; request and
	// response rarely share a marker, and when they do the response wins — it
	// carries the content-encoding that explains the response skeleton).
	for k, v := range safeHeaderValues(e.respHeaders) {
		if fp.SafeHeaders == nil {
			fp.SafeHeaders = map[string]string{}
		}
		fp.SafeHeaders[k] = v
	}
	if len(e.wsMsgs) > 0 {
		fp.Request, fp.Response = shapeWS(e.wsMsgs, true), shapeWS(e.wsMsgs, false)
		return fp
	}
	reqType, respType := headerValue(e.reqHeaders, "content-type"), headerValue(e.respHeaders, "content-type")
	if len(e.rawReq) > 0 {
		fp.Request = shapeBodyAs(e.rawReq, "", bodyFormat{contentType: reqType, peerType: respType,
			msgEncoding: firstHeader(e.reqHeaders, "grpc-encoding", "connect-content-encoding")})
	}
	if len(e.rawResp) > 0 {
		fp.Response = shapeBodyAs(e.rawResp, e.respEncoding, bodyFormat{contentType: respType, peerType: reqType,
			msgEncoding: firstHeader(e.respHeaders, "grpc-encoding", "connect-content-encoding")})
	}
	return fp
}

// firstHeader is the first of names present in hdrs.
func firstHeader(hdrs map[string]string, names ...string) string {
	for _, n := range names {
		if v := headerValue(hdrs, n); v != "" {
			return v
		}
	}
	return ""
}

// Fingerprint is the structure-only fingerprint the sampler builds for e,
// whether or not e would be sampled: e's bodies must still be attached (a
// processor's OnComplete hook). The capture corpus asserts it per case.
func Fingerprint(e *Event) *SchemaFingerprint {
	fp := buildSchemaFingerprint(e, "")
	if fp != nil {
		fp.Shape = ShapeOf(fp)
	}
	return fp
}

// shapeBody classifies a body with no headers to go by (shapeBodyAs).
func shapeBody(raw []byte, encoding string) *BodyShape {
	return shapeBodyAs(raw, encoding, bodyFormat{})
}

// shapeBodyAs classifies a body and builds its structure. encoding is the
// declared content-encoding of this body on the wire. Encodings the
// extractors can decode (gzip, br, zstd) are decoded first, so the skeleton
// shows the structure they actually see; an encoding we can't decode stays
// kind=binary, since that is itself something unhandled. ByteLen and
// ContentEncoding always describe the wire bytes.
//
// In order: a gRPC or Connect body by its content-type (schema_proto.go); an
// SSE stream; JSON, whole or cut; a reply labelled otherwise whose request
// was a Connect or gRPC stream (claude.ai's timeline says
// text/event-stream); else text or binary.
func shapeBodyAs(raw []byte, encoding string, f bodyFormat) *BodyShape {
	bs := &BodyShape{ByteLen: len(raw), ContentEncoding: encoding}
	if len(raw) == 0 {
		bs.Kind = "empty"
		return bs
	}
	if !decodable(encoding) {
		bs.Kind = "binary"
		return bs
	}
	if plain, err := decodeBody(raw, encoding); err == nil {
		raw = plain
	} else {
		bs.Kind = "binary"
		return bs
	}
	if framing, codec, ok := framingOf(f.contentType); ok {
		if framing != "" && shapeFramed(bs, raw, framing, codec, f.msgEncoding) {
			return bs
		}
		if framing == "" && codec == "proto" && shapeProto(bs, raw) {
			return bs
		}
	}
	trimmed := trimLeadingSpace(raw)
	// SSE: lines framed as "event:"/"data:". Every event type's skeleton, so a
	// streaming response we don't recognize still shows its structure.
	if looksSSE(trimmed) {
		bs.Kind = "sse"
		bs.Events, bs.Truncated = sseEvents(trimmed)
		return bs
	}
	// JSON object or array? Whole, or cut at the buffer: its prefix.
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		var v interface{}
		n := 0
		cut := false
		ok := json.Unmarshal(raw, &v) == nil
		if !ok {
			v, cut, ok = prefixJSON(trimmed, &n)
			n = 0
		}
		if ok {
			sk := skeleton(v, 0, &n)
			bs.Kind = "json"
			if b, err := json.Marshal(sk); err == nil {
				bs.Skeleton = b
			}
			bs.Truncated = cut || n >= maxFingerprintNodes
			return bs
		}
	}
	if framing, _, ok := framingOf(f.peerType); ok && framing != "" && shapeFramed(bs, raw, framing, "proto", f.msgEncoding) {
		return bs
	}
	// Fallback: valid utf8 text vs. binary.
	if utf8.Valid(raw) {
		bs.Kind = "text"
	} else {
		bs.Kind = "binary"
	}
	return bs
}

// skeleton recursively replaces a decoded JSON value with its structural type.
// Scalars become type strings; a string additionally carries a coarse length
// bucket (e.g. "str(<=64)"). No scalar value is ever copied. Object keys are
// preserved (keys are structure). n counts visited nodes against the global cap.
func skeleton(v interface{}, depth int, n *int) interface{} {
	*n++
	if *n >= maxFingerprintNodes || depth >= maxFingerprintDepth {
		return "…truncated…"
	}
	switch t := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(t))
		// Keys are kept verbatim (they ARE the schema we want to read); only the
		// VALUE under each key is reduced to its type. We do not inspect or redact
		// keys — see the package contract: values are scrubbed, keys are not.
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out[k] = skeleton(t[k], depth+1, n)
		}
		return out
	case []interface{}:
		// Represent an array as [len] plus the skeleton of a FEW sample elements
		// (not all — a 10k-element array needn't cost 10k nodes). We fold distinct
		// element shapes so a homogeneous array collapses to one shape.
		shapes := []interface{}{}
		seen := map[string]struct{}{}
		for _, el := range t {
			s := skeleton(el, depth+1, n)
			key, _ := json.Marshal(s)
			if _, dup := seen[string(key)]; dup {
				continue
			}
			seen[string(key)] = struct{}{}
			shapes = append(shapes, s)
			if len(shapes) >= 5 || *n >= maxFingerprintNodes {
				break
			}
		}
		return map[string]interface{}{
			fmt.Sprintf("array[%d]", len(t)): shapes,
		}
	case string:
		return fmt.Sprintf("str(%s)", lenBucket(len(t)))
	case strLen:
		return fmt.Sprintf("str(%s)", lenBucket(int(t)))
	case float64:
		// encoding/json decodes all numbers to float64; distinguish integers.
		if t == float64(int64(t)) {
			return "int"
		}
		return "float"
	case bool:
		return "bool"
	case nil:
		return "null"
	default:
		return "unknown"
	}
}

// lenBucket maps a string length to a coarse bucket, so we see rough field sizes
// (a 3-char "role" vs a 4000-char prompt) without any content and without a
// precise length that could, in aggregate, fingerprint a specific value.
func lenBucket(n int) string {
	switch {
	case n == 0:
		return "0"
	case n <= 8:
		return "<=8"
	case n <= 64:
		return "<=64"
	case n <= 512:
		return "<=512"
	case n <= 4096:
		return "<=4k"
	default:
		return ">4k"
	}
}

// looksSSE reports whether the body is server-sent-events framed (starts with an
// "event:" or "data:" line). Prefix-only; never scans content.
func looksSSE(b []byte) bool {
	return hasBytePrefix(b, "event:") || hasBytePrefix(b, "data:")
}

// sseEvents is every event type's skeleton (BodyShape.Events). An event's
// data that is JSON is its skeleton (a cut one, at the buffer, its prefix's);
// any other data is a string by length. Linear in the body.
func sseEvents(b []byte) (map[string][]json.RawMessage, bool) {
	vs := newVariants()
	var name, data []byte
	hasData := false
	flush := func() {
		if hasData || len(name) > 0 {
			typ := SampleTypeName(string(name))
			if len(name) == 0 {
				typ = ""
			}
			vs.addEvent(typ, trimLeadingSpace(data))
		}
		name, data, hasData = nil, data[:0], false
	}
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte("\n"))
		b = rest
		line = bytes.TrimRight(line, "\r")
		switch {
		case len(line) == 0:
			flush()
		case hasBytePrefix(line, "event:"):
			name = bytes.TrimSpace(line[len("event:"):])
		case hasBytePrefix(line, "data:"):
			if hasData {
				data = append(data, '\n')
			}
			data, hasData = append(data, bytes.TrimPrefix(line[len("data:"):], []byte(" "))...), true
		}
	}
	flush()
	return vs.out(), vs.truncated
}

// SampleTypeName is an event or message type as a sample keys it: the name
// when it reads as a token of structure (letters, digits, "._-:/", at most
// 64 characters, at most three digits: never an id), else "other". Types are
// the protocol's names (content_block_delta, response.created); the check
// keeps anything else out.
func SampleTypeName(s string) string {
	if s == "" || len(s) > 64 {
		return "other"
	}
	digits := 0
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '.', c == '-', c == ':', c == '/':
		default:
			return "other"
		}
	}
	if digits > 3 {
		return "other"
	}
	return s
}

// variants collects a stream's distinct structures by type, within the caps
// (maxShapeTypes, maxShapeVariants, and maxFingerprintNodes over all kept).
type variants struct {
	m         map[string][]json.RawMessage
	seen      map[string]bool
	nodes     int
	truncated bool
}

func newVariants() *variants {
	return &variants{m: map[string][]json.RawMessage{}, seen: map[string]bool{}}
}

// add keeps sk (n nodes) as a variant of typ, unless an equal structure is
// kept already (variantKey: paths and base types, not length buckets or
// array lengths) or a cap is hit (then truncated).
func (v *variants) add(typ string, sk any, n int) {
	if s, ok := sk.(string); ok && s == "…truncated…" || n >= maxFingerprintNodes {
		v.truncated = true
	}
	if _, ok := v.m[typ]; !ok {
		if len(v.m) >= maxShapeTypes {
			v.truncated = true
			return
		}
		v.m[typ] = []json.RawMessage{}
	}
	key := typ + "\x00" + variantKey(sk)
	if v.seen[key] {
		return
	}
	if len(v.m[typ]) >= maxShapeVariants || v.nodes+n > maxFingerprintNodes {
		v.truncated = true
		return
	}
	b, err := json.Marshal(sk)
	if err != nil {
		return
	}
	v.seen[key] = true
	v.nodes += n
	v.m[typ] = append(v.m[typ], b)
}

// addJSON keeps a JSON payload's skeleton (its prefix's when it's cut);
// anything else is a string by length.
func (v *variants) addJSON(typ string, payload []byte) {
	sk, n, cut := payloadSkeleton(payload)
	v.truncated = v.truncated || cut
	v.add(typ, sk, n)
}

// addEvent keeps an SSE event's data; typ "" names it by the data's "type".
func (v *variants) addEvent(typ string, payload []byte) {
	sk, n, cut := payloadSkeleton(payload)
	v.truncated = v.truncated || cut
	if typ == "" {
		typ = "message"
		if m, ok := sk.(map[string]any); ok {
			if _, has := m["type"]; has {
				var head struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(payload, &head) == nil && head.Type != "" {
					typ = SampleTypeName(head.Type)
				}
			}
		}
	}
	v.add(typ, sk, n)
}

// payloadSkeleton is a JSON payload's skeleton and its nodes, and whether it
// was cut; a payload that isn't JSON is a string by its length.
func payloadSkeleton(p []byte) (sk any, n int, cut bool) {
	if len(p) > 0 && (p[0] == '{' || p[0] == '[') {
		var x any
		ok := json.Unmarshal(p, &x) == nil
		if !ok {
			pn := 0
			x, cut, ok = prefixJSON(p, &pn)
		}
		if ok {
			sk = skeleton(x, 0, &n)
			return sk, n, cut
		}
	}
	return fmt.Sprintf("str(%s)", lenBucket(len(p))), 1, false
}

// out is the variants kept (nil when none).
func (v *variants) out() map[string][]json.RawMessage {
	if len(v.m) == 0 {
		return nil
	}
	return v.m
}

// variantKey is a skeleton's structure: its leaf paths and their base types
// (a string of any length is "str"), sorted.
func variantKey(sk any) string {
	var lines []string
	var walk func(v any, p string)
	walk = func(v any, p string) {
		switch x := v.(type) {
		case map[string]any:
			if len(x) == 0 {
				lines = append(lines, p+"{}")
			}
			for k, c := range x {
				if arrayKey.MatchString(k) || k == "repeated" {
					k = "[]"
				}
				walk(c, p+"."+k)
			}
		case []any:
			if len(x) == 0 {
				lines = append(lines, p+"[]")
			}
			for _, c := range x {
				walk(c, p)
			}
		case string:
			if i := strings.IndexByte(x, '('); i > 0 {
				x = x[:i]
			}
			lines = append(lines, p+":"+x)
		default:
			lines = append(lines, p+":?")
		}
	}
	walk(sk, "")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// WSMessageSample is one WebSocket message kept for its connection's schema
// sample (extproc keeps the first of each type and direction, cut to a cap):
// its direction (Up: client to server), its type (SampleTypeName of a JSON
// message's "type", else "text" or "binary"), and its payload, decoded.
type WSMessageSample struct {
	Up        bool
	Type      string
	Payload   []byte
	Truncated bool // cut at the cap: a JSON payload's prefix is read
}

// SampleWebSocket reports whether a WebSocket connection's messages are
// kept for a schema sample: its endpoint isn't in the catalog, or is a
// backlog one (a parsed endpoint's turns are read already; an ignored or
// counted one is judged).
func SampleWebSocket(host, method, path string) bool {
	ep := LookupEndpoint(host, method, path)
	return ep == nil || ep.Status == StatusBacklog
}

// shapeWS is one direction's messages (kind "ws"): a skeleton per type,
// JSON's, a binary message's protobuf field tree, or a string or bytes by
// length. nil when that direction sent none.
func shapeWS(msgs []WSMessageSample, up bool) *BodyShape {
	vs := newVariants()
	total := 0
	for _, m := range msgs {
		if m.Up != up {
			continue
		}
		total += len(m.Payload)
		p := trimLeadingSpace(m.Payload)
		switch {
		case len(p) > 0 && (p[0] == '{' || p[0] == '['):
			vs.addJSON(m.Type, p)
		case pbwire.IsMessage(m.Payload) && !isPrintable(m.Payload):
			n := 0
			vs.add(m.Type, protoSkeleton(m.Payload, 0, &n), n)
		case utf8.Valid(m.Payload):
			vs.add(m.Type, fmt.Sprintf("str(%s)", lenBucket(len(m.Payload))), 1)
		default:
			vs.add(m.Type, fmt.Sprintf("bytes(%s)", lenBucket(len(m.Payload))), 1)
		}
		vs.truncated = vs.truncated || m.Truncated
	}
	if len(vs.m) == 0 {
		return nil
	}
	return &BodyShape{ByteLen: total, Kind: "ws", Messages: vs.out(), Truncated: vs.truncated}
}

// sortedHeaderNames returns the lowercased, sorted header names present. Names
// are structure (which headers were on the wire); no values are included.
func sortedHeaderNames(hdrs map[string]string) []string {
	if len(hdrs) == 0 {
		return nil
	}
	out := make([]string, 0, len(hdrs))
	for k := range hdrs {
		out = append(out, strings.ToLower(k))
	}
	sort.Strings(out)
	return out
}

// safeHeaderValues returns the values of allowlisted non-secret marker headers
// only. A header in the sensitive set is never returned even if (mistakenly)
// added to the allowlist.
func safeHeaderValues(hdrs map[string]string) map[string]string {
	if len(hdrs) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range hdrs {
		lk := strings.ToLower(k)
		if _, ok := safeHeaderAllowlist[lk]; !ok {
			continue
		}
		if IsSensitiveHeader(lk) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[lk] = v
	}
	return out
}

// trimLeadingSpace returns b without leading ASCII whitespace, without allocating
// when there is none.
func trimLeadingSpace(b []byte) []byte {
	i := 0
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return b[i:]
		}
	}
	return b[i:]
}

// hasBytePrefix reports whether b starts with prefix (after no allocation).
func hasBytePrefix(b []byte, prefix string) bool {
	if len(b) < len(prefix) {
		return false
	}
	return string(b[:len(prefix)]) == prefix
}

// isProviderError reports whether a response body is a JSON object with a
// top-level "error" key, the error shape Anthropic, OpenAI and Gemini share.
func isProviderError(raw []byte, encoding string) bool {
	if len(raw) == 0 || !decodable(encoding) {
		return false
	}
	plain, err := decodeBody(raw, encoding)
	if err != nil {
		return false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(plain, &top) != nil {
		return false
	}
	_, ok := top["error"]
	return ok
}

// usesTools reports whether a request's conversation carries tool blocks
// (tool_use, tool_result, server_tool_use), i.e. tools are in play somewhere.
func usesTools(raw []byte) bool {
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &req) != nil {
		return false
	}
	for _, m := range req.Messages {
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_use" || b.Type == "tool_result" || b.Type == "server_tool_use" {
				return true
			}
		}
	}
	return false
}
