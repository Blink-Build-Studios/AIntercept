package events

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pbwire"
)

// The richer schema samples (docs/SCHEMA_REPORT.md, "Body kinds"): protobuf
// field trees (gRPC, Connect, bare), every SSE event type, a WebSocket's
// message types, and a cut JSON body's prefix. Each is tested on the capture
// corpus's real (anonymized) bodies; docs/PROVIDERS.md's rule.

const capturesRoot = "testdata/captures"

// corpusHalf is one half of a corpus case: its decoded body and headers.
type corpusHalf struct {
	body    []byte
	headers map[string]string
}

// loadHalf reads a case's request or response (the capture package's layout;
// events can't import it).
func loadHalf(t *testing.T, dir, half string) corpusHalf {
	t.Helper()
	var meta struct {
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	b, err := os.ReadFile(filepath.Join(capturesRoot, dir, half+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	h := corpusHalf{headers: meta.Headers}
	if meta.Body != "" {
		if h.body, err = os.ReadFile(filepath.Join(capturesRoot, dir, meta.Body)); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// fingerprintCase is the fingerprint the sampler builds for a case's call.
func fingerprintCase(t *testing.T, dir string) *SchemaFingerprint {
	t.Helper()
	req, resp := loadHalf(t, dir, "request"), loadHalf(t, dir, "response")
	e := Event{Phase: PhaseComplete, Path: "/x"}
	e.AttachBodies(req.body, resp.body, "", resp.headers)
	e.AttachRequestHeaders(req.headers)
	fp := buildSchemaFingerprint(&e, "test")
	if fp == nil {
		t.Fatal("no fingerprint")
	}
	return fp
}

func decodeSkeleton(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("skeleton isn't JSON: %v", err)
	}
	return v
}

// protoStrings are the printable strings of at least min bytes anywhere in
// a message's field tree: the values a sample must never carry.
func protoStrings(b []byte, min int, out map[string]bool) {
	fs, err := pbwire.Fields(b)
	if err != nil {
		return
	}
	for _, f := range fs {
		if f.Type != pbwire.Len {
			continue
		}
		if utf8.Valid(f.Val) && len(f.Val) >= min && isPrintable(f.Val) {
			out[string(f.Val)] = true
		}
		protoStrings(f.Val, min, out)
	}
}

// jsonStrings adds a JSON document's string values of at least min bytes
// to out, and its keys to keys: a value that is also a key somewhere is
// dropped before checking (keys are kept, by contract; dropKeys).
func jsonStrings(v any, min int, out, keys map[string]bool) {
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if len(x) >= min {
				out[x] = true
			}
		case []any:
			for _, el := range x {
				walk(el)
			}
		case map[string]any:
			for k, el := range x {
				keys[k] = true
				walk(el)
			}
		}
	}
	walk(v)
}

func dropKeys(values, keys map[string]bool) {
	for k := range keys {
		delete(values, k)
	}
}

// assertNoValues fails if any of the values appears in the marshalled shape
// as a string (a value is only ever copied whole).
func assertNoValues(t *testing.T, shape any, values map[string]bool) {
	t.Helper()
	b, err := json.Marshal(shape)
	if err != nil {
		t.Fatal(err)
	}
	for v := range values {
		q, _ := json.Marshal(v)
		if bytes.Contains(b, q) {
			t.Fatalf("the sample carries a value from the body (%d bytes) ", len(v))
		}
	}
}

// ── Protobuf ─────────────────────────────────────────────────────────────────

// Connect unary (application/proto, both halves): a bare message's field tree.
func TestShape_ConnectUnary(t *testing.T) {
	fp := fingerprintCase(t, "anthropic/claude-desktop/rpc-send")
	r := fp.Request
	if r.Kind != "protobuf" || r.Framing != "" || len(r.Skeleton) == 0 || r.Truncated {
		t.Fatalf("request: %+v", r)
	}
	tree, ok := decodeSkeleton(t, r.Skeleton).(map[string]any)
	if !ok || tree["2"] == nil {
		t.Fatalf("a PerformAction send is field 2 at the top: %s", r.Skeleton)
	}
	// The send's prompt (2.3) is a string; the model (2.57.2 or 2.7.2) too.
	send, _ := tree["2"].(map[string]any)
	if s, _ := send["3"].(string); !strings.HasPrefix(s, "string(") {
		t.Fatalf("the prompt is a string by its length bucket: %v", send["3"])
	}
	values := map[string]bool{}
	protoStrings(loadHalf(t, "anthropic/claude-desktop/rpc-send", "request").body, 6, values)
	if len(values) == 0 {
		t.Fatal("the test found no values to look for")
	}
	assertNoValues(t, fp, values)
	if fp.Response == nil || fp.Response.Kind != "protobuf" {
		t.Fatalf("response: %+v", fp.Response)
	}
}

// Connect streaming: a StreamTimeline's reply is labelled text/event-stream
// but is Connect (the request says so). Its messages, some gzip-compressed
// (the case's connect-content-encoding is anonymized: gzip is tried), and its
// end-of-stream JSON.
func TestShape_ConnectStream(t *testing.T) {
	for _, dir := range []string{"anthropic/claude-desktop/rpc-timeline-turn", "anthropic/claude-desktop/rpc-timeline-approval", "anthropic/claude-desktop/rpc-timeline-error"} {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			fp := fingerprintCase(t, dir)
			r := fp.Response
			if r.Kind != "protobuf" || r.Framing != "connect" || len(r.Messages["message"]) == 0 || len(r.Messages["end"]) != 1 {
				t.Fatalf("response: kind %q framing %q messages %v", r.Kind, r.Framing, typesOf(r.Messages))
			}
			if bytes.Contains(r.Messages["message"][0], []byte("compressed(")) {
				t.Fatalf("a compressed envelope is decoded: %s", r.Messages["message"][0])
			}
			if enc := loadHalf(t, dir, "response").headers["connect-content-encoding"]; enc != "gzip" {
				t.Fatalf("the case declares its messages' encoding (capture keeps it): %q", enc)
			}
			resp := loadHalf(t, dir, "response").body
			values := map[string]bool{}
			for _, env := range envelopesOf(t, resp) {
				protoStrings(env, 6, values)
			}
			assertNoValues(t, fp, values)
			// The request is a bare connect+proto message, enveloped.
			if fp.Request.Kind != "protobuf" || fp.Request.Framing != "connect" {
				t.Fatalf("request: %+v", fp.Request)
			}
		})
	}
}

// envelopesOf is a Connect body's messages, decompressed.
func envelopesOf(t *testing.T, body []byte) [][]byte {
	t.Helper()
	envs, rest := pbwire.Envelopes(body, 0)
	if len(rest) > 0 {
		t.Fatal("a cut envelope in a corpus body")
	}
	var out [][]byte
	for _, e := range envs {
		d := e.Data
		if e.Flags&pbwire.FlagCompressed != 0 {
			zr, err := gzip.NewReader(bytes.NewReader(d))
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(zr); err != nil {
				t.Fatal(err)
			}
			d = buf.Bytes()
		}
		out = append(out, d)
	}
	return out
}

// envelope frames one message as gRPC and Connect do.
func envelope(flags byte, msg []byte) []byte {
	h := []byte{flags, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[1:], uint32(len(msg)))
	return append(h, msg...)
}

func gzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// gRPC: the 5-byte prefix, per-message gzip by grpc-encoding.
//
// TODO(#138): no gRPC traffic has been captured yet. These frame real
// (anonymized) Connect messages from the corpus as gRPC would; a real gRPC
// unary and server-stream case (capture-fixture, from a gRPC client steered
// through the catch-all route) replaces them.
func TestShape_GRPC(t *testing.T) {
	msg := loadHalf(t, "anthropic/claude-desktop/rpc-send", "request").body
	bare := shapeBodyAs(msg, "", bodyFormat{contentType: "application/proto"})
	for _, c := range []struct {
		name, ct, enc string
		body          []byte
	}{
		{"unary", "application/grpc", "", envelope(0, msg)},
		{"unary +proto, gzip", "application/grpc+proto", "gzip", envelope(1, gzipBytes(t, msg))},
	} {
		s := shapeBodyAs(c.body, "", bodyFormat{contentType: c.ct, msgEncoding: c.enc})
		if s.Kind != "protobuf" || s.Framing != "grpc" || len(s.Messages["message"]) != 1 {
			t.Fatalf("%s: %+v", c.name, s)
		}
		if string(s.Messages["message"][0]) != string(bare.Skeleton) {
			t.Fatalf("%s: a gRPC message's tree is the bare message's:\n%s\n%s", c.name, s.Messages["message"][0], bare.Skeleton)
		}
	}
	// A server stream: the timeline's messages, as gRPC frames.
	var stream []byte
	msgs := envelopesOf(t, loadHalf(t, "anthropic/claude-desktop/rpc-timeline-turn", "response").body)
	for _, m := range msgs[:len(msgs)-1] { // the last is Connect's end-of-stream JSON
		stream = append(stream, envelope(0, m)...)
	}
	s := shapeBodyAs(stream, "", bodyFormat{contentType: "application/grpc"})
	if s.Kind != "protobuf" || s.Framing != "grpc" || len(s.Messages["message"]) < 2 || s.Messages["end"] != nil {
		t.Fatalf("server stream: %+v", s)
	}
	// Cut mid-message: the whole messages before the cut, marked truncated.
	cut := shapeBodyAs(stream[:len(stream)-3], "", bodyFormat{contentType: "application/grpc"})
	if !cut.Truncated || len(cut.Messages["message"]) == 0 {
		t.Fatalf("a cut stream: %+v", cut)
	}
}

// A compressed message is read by the encoding the stream declares
// (grpc-encoding, connect-content-encoding); gzip only when none is.
func TestShape_MessageEncoding(t *testing.T) {
	msg := loadHalf(t, "anthropic/claude-desktop/rpc-send", "request").body
	body := envelope(pbwire.FlagCompressed, brotliBytes(t, string(msg)))
	if s := shapeBodyAs(body, "", bodyFormat{contentType: "application/grpc", msgEncoding: "br"}); bytes.Contains(s.Messages["message"][0], []byte("compressed(")) {
		t.Fatalf("declared br: %s", s.Messages["message"][0])
	}
	if s := shapeBodyAs(body, "", bodyFormat{contentType: "application/grpc"}); !bytes.Contains(s.Messages["message"][0], []byte("compressed(")) {
		t.Fatalf("undeclared, gzip is tried and fails: %s", s.Messages["message"][0])
	}
}

// A message's tree: field numbers, wire types, nested messages, repeated
// fields, and string/bytes by length bucket.
func TestProtoSkeleton(t *testing.T) {
	inner := pbwire.Append(nil, 1, pbwire.Len, []byte("tag"))
	msg := pbwire.Append(nil, 1, pbwire.Len, []byte(strings.Repeat("x", 40)))
	msg = pbwire.Append(msg, 2, pbwire.Varint, []byte{5})
	msg = pbwire.Append(msg, 3, pbwire.Len, inner)
	msg = pbwire.Append(msg, 3, pbwire.Len, inner)
	msg = pbwire.Append(msg, 4, pbwire.Len, bytes.Repeat([]byte{0xff}, 5000))
	msg = pbwire.Append(msg, 5, pbwire.I32, []byte{0, 0, 0, 1})
	msg = pbwire.Append(msg, 6, pbwire.I64, make([]byte, 8))
	msg = pbwire.Append(msg, 7, pbwire.Len, nil)
	n := 0
	var got bytes.Buffer
	enc := json.NewEncoder(&got)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(protoSkeleton(msg, 0, &n))
	want := `{"1":"string(<=64)","2":"varint","3":{"repeated":[{"1":"string(<=8)"}]},"4":"bytes(>4k)","5":"fixed32","6":"fixed64","7":"empty"}`
	if strings.TrimSpace(got.String()) != want {
		t.Fatalf("got  %s\nwant %s", got.String(), want)
	}
}

// Random bytes never panic the walker, and its caps hold: nodes and depth.
func FuzzProtoSkeleton(f *testing.F) {
	f.Add(loadSeed(f, "anthropic/claude-desktop/rpc-send/request-body.bin"))
	f.Add(bytes.Repeat([]byte{0x0a, 0x7f}, 64))
	f.Fuzz(func(t *testing.T, b []byte) {
		n := 0
		sk := protoSkeleton(b, 0, &n)
		if n > maxFingerprintNodes {
			t.Fatalf("visited %d nodes, cap %d", n, maxFingerprintNodes)
		}
		if d := skeletonDepth(sk); d > maxFingerprintDepth+1 {
			t.Fatalf("depth %d, cap %d", d, maxFingerprintDepth)
		}
		for _, ct := range []string{"application/grpc", "application/connect+proto", "application/proto"} {
			s := shapeBodyAs(b, "", bodyFormat{contentType: ct, msgEncoding: "gzip"})
			if s == nil || s.Kind == "" {
				t.Fatal("no shape")
			}
		}
	})
}

func loadSeed(f *testing.F, rel string) []byte {
	b, err := os.ReadFile(filepath.Join(capturesRoot, rel))
	if err != nil {
		f.Fatal(err)
	}
	return b
}

func skeletonDepth(v any) int {
	d := 0
	switch x := v.(type) {
	case map[string]any:
		for _, c := range x {
			d = max(d, skeletonDepth(c))
		}
		return d + 1
	case []any:
		for _, c := range x {
			d = max(d, skeletonDepth(c))
		}
		return d + 1
	}
	return 0
}

// ── SSE ──────────────────────────────────────────────────────────────────────

// Every event type gets its skeleton, keyed by its event: line; each type's
// distinct structures are its variants (a content_block_delta of text and one
// of tool input JSON are two).
func TestShape_SSEEveryEventType(t *testing.T) {
	fp := fingerprintCase(t, "anthropic/claude-code/model-stream-tools")
	r := fp.Response
	if r.Kind != "sse" || len(r.Skeleton) != 0 {
		t.Fatalf("response: %+v", r)
	}
	want := []string{"content_block_delta", "content_block_start", "content_block_stop", "message_delta", "message_start", "message_stop", "ping"}
	if got := typesOf(r.Events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event types: got %v, want %v", got, want)
	}
	if !bytes.Contains(r.Events["message_start"][0], []byte(`"usage"`)) {
		t.Fatalf("message_start's skeleton: %s", r.Events["message_start"][0])
	}
	values, keys := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(string(loadHalf(t, "anthropic/claude-code/model-stream-tools", "response").body), "\n") {
		if p, ok := strings.CutPrefix(line, "data: "); ok {
			var v any
			if json.Unmarshal([]byte(p), &v) == nil {
				jsonStrings(v, 6, values, keys)
			}
		}
	}
	for _, typ := range want {
		delete(values, typ) // the event types are the keys, by design
	}
	dropKeys(values, keys)
	assertNoValues(t, fp, values)
}

// Without event: lines, a JSON data's "type" names the event; without either,
// the SSE default, "message". A name that isn't a token is "other".
func TestShape_SSETypeNames(t *testing.T) {
	body := "data: {\"type\":\"response.created\",\"a\":1}\n\n" +
		"data: {\"choices\":[]}\n\n" +
		"data: [DONE]\n\n" +
		"event: user 0123456789 secret\ndata: {}\n\n"
	s := shapeBody([]byte(body), "")
	if got := strings.Join(typesOf(s.Events), ","); got != "message,other,response.created" {
		t.Fatalf("types: %s", got)
	}
	if len(s.Events["message"]) != 2 {
		t.Fatalf("a JSON and a non-JSON data are two variants: %s", s.Events["message"])
	}
	if strings.Contains(string(mustJSON(t, s)), "secret") {
		t.Fatal("a non-token event name was kept")
	}
}

// The caps: types and variants per type.
func TestShape_SSECaps(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxShapeTypes+10; i++ {
		b.WriteString("event: t_" + strings.Repeat("a", i%20) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "\ndata: {}\n\n")
	}
	for i := 0; i < maxShapeVariants+5; i++ {
		b.WriteString("event: v\ndata: {\"k" + strings.Repeat("x", i) + "\":1}\n\n")
	}
	s := shapeBody([]byte(b.String()), "")
	if len(s.Events) > maxShapeTypes || !s.Truncated {
		t.Fatalf("%d types (cap %d), truncated %v", len(s.Events), maxShapeTypes, s.Truncated)
	}
}

// ── Cut JSON ─────────────────────────────────────────────────────────────────

// A JSON body cut at the buffer: the skeleton of its prefix, marked truncated,
// never text. Cut anywhere in a real body, the prefix's keys are the body's.
func TestShape_TruncatedJSON(t *testing.T) {
	full := bytes.TrimSpace(loadHalf(t, "anthropic/claude-code/model-thread-create", "request").body)
	whole := shapeBody(full, "")
	if whole.Kind != "json" || whole.Truncated {
		t.Fatalf("the whole body: %+v", whole)
	}
	wholePaths := pathSet(t, whole.Skeleton)
	for _, at := range []int{1, 2, 10, 100, 1000, len(full) / 3, len(full) / 2, len(full) - 1} {
		s := shapeBody(full[:at], "")
		if s.Kind != "json" || !s.Truncated {
			t.Fatalf("cut at %d: kind %q truncated %v", at, s.Kind, s.Truncated)
		}
		for p := range pathSet(t, s.Skeleton) {
			if !wholePaths[p] && !prefixOfAny(p, wholePaths) {
				t.Fatalf("cut at %d: path %q isn't the body's", at, p)
			}
		}
	}
	// Not cut: malformed JSON isn't a prefix of anything.
	for _, bad := range []string{`{"a":1}}`, `{"a" 1}`, `[1,,2]`, `{"a":tru e}`} {
		if s := shapeBody([]byte(bad), ""); s.Kind != "text" {
			t.Errorf("%s: kind %q, want text", bad, s.Kind)
		}
	}
}

// The cut JSON corpus case: a catalog response past the 512 KiB buffer.
func TestShape_TruncatedJSONCase(t *testing.T) {
	const dir = "openai/codex/catalog-models-cut"
	resp := loadHalf(t, dir, "response")
	if len(resp.body) <= 512<<10 {
		t.Fatalf("the case's body is %d bytes: it must be over the response buffer", len(resp.body))
	}
	cut := resp.body[:512<<10] // what the observer buffers
	s := shapeBody(cut, "")
	if s.Kind != "json" || !s.Truncated || !bytes.Contains(s.Skeleton, []byte(`"models"`)) {
		t.Fatalf("got kind %q truncated %v", s.Kind, s.Truncated)
	}
	var v any
	if err := json.Unmarshal(resp.body, &v); err != nil {
		t.Fatal(err)
	}
	values, keys := map[string]bool{}, map[string]bool{}
	jsonStrings(v, 6, values, keys)
	dropKeys(values, keys)
	assertNoValues(t, s, values)
}

func pathSet(t *testing.T, sk json.RawMessage) map[string]bool {
	out := map[string]bool{}
	skeletonPaths(decodeSkeleton(t, sk), "", out)
	return out
}

// prefixOfAny: a cut path ends early (an object cut before its first key is
// "p{}", an array before its first element "p[]").
func prefixOfAny(p string, set map[string]bool) bool {
	p = strings.TrimSuffix(strings.TrimSuffix(p, "{}"), "[]")
	for q := range set {
		if strings.HasPrefix(q, p) {
			return true
		}
	}
	return false
}

func FuzzPrefixJSON(f *testing.F) {
	f.Add([]byte(`{"a":[1,{"b":"c`))
	f.Add([]byte(`[[[[[[`))
	f.Fuzz(func(t *testing.T, b []byte) {
		n := 0
		v, _, ok := prefixJSON(b, &n)
		if ok {
			_ = skeleton(v, 0, &n)
		}
	})
}

// ── WebSocket ────────────────────────────────────────────────────────────────

// A connection's messages: a skeleton per type, client messages in the
// request half, server messages in the response half. Codex's responses
// WebSocket (real, anonymized).
func TestShape_WebSocket(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(capturesRoot, "openai/codex/model-ws/websocket.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var msgs []WSMessageSample
	values, keys := map[string]bool{}, map[string]bool{}
	types := map[string]bool{}
	for _, l := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		var m struct {
			Dir string          `json:"dir"`
			Msg json.RawMessage `json:"msg"`
		}
		if err := json.Unmarshal(l, &m); err != nil || len(m.Msg) == 0 {
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(m.Msg, &head)
		types[head.Type] = true
		msgs = append(msgs, WSMessageSample{Up: m.Dir == "up", Type: head.Type, Payload: m.Msg})
		var v any
		_ = json.Unmarshal(m.Msg, &v)
		jsonStrings(v, 6, values, keys)
	}
	e := Event{Phase: PhaseWSConnection, Transport: TransportWebSocket, Host: "h", Method: "GET", Path: "/ws-unknown"}
	e.AttachBodies(nil, nil, "", nil)
	e.AttachWSMessages(msgs)
	e.ExtractDeferred()
	sample, ok := e.SampleIfUnrecognized()
	if !ok {
		t.Fatal("an unnamed WebSocket endpoint's connection is sampled")
	}
	fp := sample.SchemaFingerprint
	if fp.Reason != "websocket" || fp.Request.Kind != "ws" || fp.Response.Kind != "ws" {
		t.Fatalf("got %+v", fp)
	}
	if got := typesOf(fp.Request.Messages); strings.Join(got, ",") != "response.create" {
		t.Fatalf("client message types: %v", got)
	}
	if len(fp.Response.Messages) < 10 || fp.Response.Messages["response.completed"] == nil {
		t.Fatalf("server message types: %v", typesOf(fp.Response.Messages))
	}
	for typ := range types {
		delete(values, typ)
	}
	dropKeys(values, keys)
	assertNoValues(t, fp, values)
	// A new message type is a new shape.
	before := fp.Shape
	e2 := Event{Phase: PhaseWSConnection, Transport: TransportWebSocket, Host: "h", Method: "GET", Path: "/ws-unknown"}
	e2.AttachBodies(nil, nil, "", nil)
	e2.AttachWSMessages(append(msgs, WSMessageSample{Type: "brand.new", Payload: []byte(`{"type":"brand.new"}`)}))
	e2.ExtractDeferred()
	s2, _ := e2.SampleIfUnrecognized()
	if s2.SchemaFingerprint.Shape == before {
		t.Fatal("a new message type must be a new shape")
	}
}

// Only a connection the catalog doesn't name, or names as backlog, is sampled.
func TestSampleWebSocket(t *testing.T) {
	withCatalog(t, `{"channels":{"x":""},"endpoints":[
		{"id":"b","hosts":["h"],"path":"/backlog","channel":"x","status":"backlog","note":"n"},
		{"id":"p","hosts":["h"],"path":"/parsed","channel":"x","status":"parsed"}]}`)
	for path, want := range map[string]bool{"/backlog": true, "/parsed": false, "/new": true} {
		if got := SampleWebSocket("h", "GET", path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

// ── Shapes ───────────────────────────────────────────────────────────────────

// The shapes of the kinds that didn't change stay as they were (the ignored
// entries' reviewed shapes are these hashes); the new fields enter the hash.
func TestShapeOf_Stable(t *testing.T) {
	for _, c := range []struct{ req, resp, want string }{
		{`{"a":{"b":[1,{"c":"x"}]},"d":null}`, `{"e":true}`, "73157594f4ccaa70"},
		{`plain text`, "\x00\x01\x02", "4c49f7aed3b4572d"},
		{``, `{}`, "af2b391f3f177550"},
	} {
		fp := &SchemaFingerprint{}
		if c.req != "" {
			fp.Request = shapeBody([]byte(c.req), "")
		}
		fp.Response = shapeBody([]byte(c.resp), "")
		if got := ShapeOf(fp); got != c.want {
			t.Errorf("%q %q: shape %s, want %s", c.req, c.resp, got, c.want)
		}
	}
	sse := func(body string) string {
		return ShapeOf(&SchemaFingerprint{Response: shapeBody([]byte(body), "")})
	}
	one := "event: a\ndata: {\"x\":1}\n\n"
	if sse(one) == sse(one+"event: b\ndata: {\"x\":1}\n\n") {
		t.Error("a new event type is a new shape")
	}
	if sse(one) != sse(one+"event: a\ndata: {\"x\":2}\n\n") {
		t.Error("the same event's values don't change the shape")
	}
	msg := pbwire.Append(nil, 1, pbwire.Varint, []byte{1})
	if ShapeOf(&SchemaFingerprint{Request: shapeBodyAs(msg, "", bodyFormat{contentType: "application/proto"})}) ==
		ShapeOf(&SchemaFingerprint{Request: shapeBodyAs(envelope(0, msg), "", bodyFormat{contentType: "application/grpc"})}) {
		t.Error("the framing is part of the shape")
	}
}

func typesOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
