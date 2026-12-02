package extproc

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	pb "github.com/Blink-Build-Studios/aintercept/aintercept/interceptor/v2"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/capture"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/convo"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor/interceptortest"
)

// claude.ai through the enforcing filter (docs/INTERCEPTOR.md, "claude.ai"):
// the Connect-RPC send and its timeline, and the REST completion. Synthetic
// bodies in the real field layout.

const (
	caiService = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/"
	caiUser    = "11111111-1111-4111-8111-111111111111"
	caiReply   = "22222222-2222-4222-8222-222222222222"
)

var (
	performActionCall = []string{":authority", "claude.ai", ":method", "POST", ":path", caiService + "PerformAction",
		"content-type", "application/proto", "connect-protocol-version", "1", "accept-encoding", "gzip, br"}
	timelineCall = []string{":authority", "claude.ai", ":method", "POST", ":path", caiService + "StreamTimeline",
		"content-type", "application/connect+proto", "connect-protocol-version", "1", "connect-accept-encoding", "gzip", "accept-encoding", "gzip, br"}
)

func pbm(kv ...any) []byte {
	var out []byte
	for i := 0; i < len(kv); i += 2 {
		num := kv[i].(int)
		switch v := kv[i+1].(type) {
		case int:
			out = binary.AppendUvarint(out, uint64(num)<<3)
			out = binary.AppendUvarint(out, uint64(v))
		case string:
			out = binary.AppendUvarint(append(binary.AppendUvarint(out, uint64(num)<<3|2), nil...), uint64(len(v)))
			out = append(out, v...)
		case []byte:
			out = binary.AppendUvarint(binary.AppendUvarint(out, uint64(num)<<3|2), uint64(len(v)))
			out = append(out, v...)
		}
	}
	return out
}

func caiSend(prompt string, signed bool) []byte {
	send := []any{1, caiUser, 2, caiReply, 3, prompt, 57, pbm(2, "claude-opus-5-5")}
	if signed {
		send = append(send, 35, pbm(1, "55555555-5555-4555-8555-555555555555", 2, pbm(1, "k", 2, "sig")))
	}
	return pbm(1, pbm(2, "conv"), 2, pbm(send...))
}

func caiPrompt(t *testing.T, body []byte) string {
	t.Helper()
	r, ok := convo.Parse("claude.ai", caiService+"PerformAction", body)
	if !ok || len(r.Messages) == 0 {
		t.Fatalf("not a send: %x", body)
	}
	return r.Messages[0].Parts[0].Text
}

// The send's prompt is replaced in place; the reply (a timestamp) isn't held.
func TestClaudeAISendReplaced(t *testing.T) {
	r := newV2Rig(t, true)
	r.send(eReqHeaders(false, performActionCall...))
	out := r.send(eReqBody(string(caiSend("I'm a silly rabbit", false)), true))
	if len(out) != 2 || strings.Join(removed(out[0]), ",") != "content-length,content-encoding" {
		t.Fatalf("got %v (removed %v)", out, removed(out[0]))
	}
	b, _ := streamed(out[1])
	if got := caiPrompt(t, b); got != "I'm a tricks" {
		t.Fatalf("forwarded prompt %q", got)
	}
	if _, reqs, _ := r.fake.Snapshot(); len(reqs) != 1 || reqs[0].GetMessages()[0].GetId() != caiUser || reqs[0].GetFormat() != convo.FormatClaudeAIRPC {
		t.Fatalf("OnRequest %v", reqs)
	}
	if rows := *r.rows; len(rows) != 1 || !rows[0].Applied || rows[0].MessageID != caiUser {
		t.Fatalf("rows %+v", rows)
	}
}

// A device-signed send (the desktop app's first send in a conversation) is
// replaced like any other; its signatures go as sent.
func TestClaudeAISignedSendReplaced(t *testing.T) {
	r := newV2Rig(t, true)
	body := caiSend("I'm a silly rabbit", true)
	r.send(eReqHeaders(false, performActionCall...))
	out := r.send(eReqBody(string(body), true))
	b, _ := streamed(out[len(out)-1])
	if got := caiPrompt(t, b); got != "I'm a tricks" {
		t.Fatalf("forwarded prompt %q", got)
	}
	if !bytes.Contains(b, pbm(35, pbm(1, "55555555-5555-4555-8555-555555555555", 2, pbm(1, "k", 2, "sig")))) {
		t.Fatal("the signature changed")
	}
	if rows := *r.rows; len(rows) != 1 || !rows[0].Applied || rows[0].Reason != "" {
		t.Fatalf("rows %+v", rows)
	}
}

func refuseAll(status int32, typ string) *interceptortest.Fake {
	return &interceptortest.Fake{Request: func(*pb.RequestMessages) *pb.RequestVerdict {
		return &pb.RequestVerdict{Error: &pb.Error{HttpStatus: status, Type: typ, Message: "Not here."}}
	}}
}

// An Error: Connect's unary error on RPC; Anthropic's shape on REST.
func TestClaudeAIError(t *testing.T) {
	r := newBingRig(t, refuseAll(403, ""), interceptor.Config{})
	r.send(eReqHeaders(false, performActionCall...))
	status, ct, body := immediate(t, r.send(eReqBody(string(caiSend("hi", false)), true)))
	if status != 403 || ct != "application/json" || string(body) != `{"code":"permission_denied","message":"Not here."}` {
		t.Fatalf("connect error %d %s %s", status, ct, body)
	}
	r = newBingRig(t, refuseAll(429, "resource_exhausted"), interceptor.Config{})
	r.send(eReqHeaders(false, performActionCall...))
	if status, _, body := immediate(t, r.send(eReqBody(string(caiSend("hi", false)), true))); status != 429 || !strings.Contains(string(body), `"code":"resource_exhausted"`) {
		t.Fatalf("connect 429 %d %s", status, body)
	}

	r = newBingRig(t, refuseAll(403, ""), interceptor.Config{})
	r.send(eReqHeaders(false, ":authority", "claude.ai", ":method", "POST", ":path", "/api/organizations/o/chat_conversations/c/completion", "content-type", "application/json"))
	status, ct, body = immediate(t, r.send(eReqBody(`{"prompt":"hi","turn_message_uuids":{"human_message_uuid":"h","assistant_message_uuid":"a"}}`, true)))
	if status != 403 || ct != "application/json" || string(body) != `{"error":{"message":"Not here.","type":"permission_error"},"type":"error"}` {
		t.Fatalf("REST error %d %s %s", status, ct, body)
	}
}

// Respond on claude.ai is rewritten: the prompt asks for exactly the text.
func TestClaudeAIRespondRewritten(t *testing.T) {
	r := newBingRig(t, &interceptortest.Fake{Request: func(*pb.RequestMessages) *pb.RequestVerdict {
		return &pb.RequestVerdict{Respond: &pb.Respond{Text: "then we bong"}}
	}}, interceptor.Config{})
	r.send(eReqHeaders(false, performActionCall...))
	out := r.send(eReqBody(string(caiSend("hello", false)), true))
	b, _ := streamed(out[len(out)-1])
	if got := caiPrompt(t, b); got != convo.RespondInstruction+"then we bong" {
		t.Fatalf("forwarded %q", got)
	}
	if rows := *r.rows; len(rows) != 1 || rows[0].RespondMode != "rewritten" || !rows[0].Applied {
		t.Fatalf("rows %+v", rows)
	}
}

// The timeline: frames in the real layout (claude.ai's ids, text by
// deltas and full copies).
func tlFrame(upd []byte) []byte { return convo.ConnectFrame("", pbm(1, upd)) }
func tlEntities(ents ...[]byte) []byte {
	return tlFrame(pbm(10, pbm(1, "cursor"), 11, 1, 1, bytes.Join(ents, nil)))
}
func tlBlock(text string, done bool) []byte {
	kv := []any{1, "cblk_1", 2, "dgrp_1"}
	if done {
		kv = append(kv, 4, 1)
	}
	return pbm(5, pbm(append(kv, 9, text, 10, pbm(1, 2))...))
}
func tlPiece(text string) []byte { return tlFrame(pbm(2, pbm(1, "cblk_1", 2, text))) }

func timelineReply(pieces ...string) [][]byte {
	frames := [][]byte{tlEntities(pbm(3, pbm(1, caiReply, 3, 2)), pbm(4, pbm(1, "dgrp_1", 2, caiReply)), tlBlock("", false))}
	all := ""
	for _, p := range pieces {
		frames = append(frames, tlPiece(p))
		all += p
	}
	return append(frames, tlEntities(tlBlock(all, true)), tlFrame(pbm(6, pbm(1, 8))))
}

// pbField is a message's first length-delimited field num (a test reader).
func pbField(b []byte, num int) ([]byte, bool) {
	for i := 0; i < len(b); {
		tag, n := binary.Uvarint(b[i:])
		i += n
		switch tag & 7 {
		case 0:
			_, n = binary.Uvarint(b[i:])
			i += n
		case 2:
			l, n := binary.Uvarint(b[i:])
			i += n
			if int(tag>>3) == num {
				return b[i : i+int(l)], true
			}
			i += int(l)
		default:
			return nil, false
		}
	}
	return nil, false
}

// timelineText is the block's text as a client sees it: deltas append, a
// full copy sets it.
func timelineText(t *testing.T, out []byte) string {
	t.Helper()
	text := ""
	for i := 0; i+5 <= len(out); {
		n := int(binary.BigEndian.Uint32(out[i+1:]))
		f := out[i+5 : i+5+n]
		i += 5 + n
		upd, _ := pbField(f, 1)
		if d, ok := pbField(upd, 2); ok {
			if s, ok := pbField(d, 2); ok {
				text += string(s)
			}
		}
		if e, ok := pbField(upd, 1); ok {
			if b, ok := pbField(e, 5); ok {
				if s, ok := pbField(b, 9); ok {
					text = string(s)
				}
			}
		}
	}
	return text
}

func timelineRig(t *testing.T, f *interceptortest.Fake) *v2Rig {
	t.Helper()
	r := newBingRig(t, f, interceptor.Config{})
	r.send(eReqHeaders(false, timelineCall...))
	out := r.send(eReqBody(string(convo.ConnectFrame("", pbm(1, "conv"))), true))
	if got := strings.Join(removed(out[0]), ","); got != "accept-encoding,connect-accept-encoding" {
		t.Fatalf("removed %q: the envelopes are asked for plain", got)
	}
	// claude.ai labels some timelines text/event-stream: still Connect envelopes.
	if out := r.send(eRespHeaders(":status", "200", "content-type", "text/event-stream", "connect-content-encoding", "gzip")); len(out) != 1 {
		t.Fatalf("response headers %v", out)
	}
	return r
}

func (r *v2Rig) frames(frames [][]byte) []byte {
	var got []byte
	for i, f := range frames {
		for _, o := range r.send(eRespBody(f, i == len(frames)-1)) {
			b, _ := streamed(o)
			got = append(got, b...)
		}
	}
	return got
}

func TestClaudeAITimelineReplaced(t *testing.T) {
	r := timelineRig(t, &interceptortest.Fake{Reply: watchReply})
	out := r.frames(timelineReply("The pur", "ple ele", "phant is here."))
	if got := timelineText(t, out); got != "The [redacted] is here." || strings.Contains(string(out), "elephant") {
		t.Fatalf("client text %q", got)
	}
	seen := r.fake.RepliesSeen()
	if len(seen) == 0 || seen[0].GetMessage().GetId() != caiReply+":cblk_1" {
		t.Fatalf("OnReply ids %v", seen)
	}
}

func TestClaudeAITimelineAccepted(t *testing.T) {
	r := timelineRig(t, &interceptortest.Fake{Reply: func(*pb.ResponseMessage) *pb.MessageVerdict { return &pb.MessageVerdict{} }})
	frames := timelineReply("Hello, ", "world.")
	if out := r.frames(frames); !bytes.Equal(out, bytes.Join(frames, nil)) {
		t.Fatal("an accepted timeline changed")
	}
}

// A compressed envelope can't be re-encoded: it and the rest pass
// unevaluated.
func TestClaudeAITimelineCompressedPasses(t *testing.T) {
	r := timelineRig(t, &interceptortest.Fake{Reply: watchReply})
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write(pbm(1, pbm(2, pbm(1, "cblk_1", 2, "purple elephant"))))
	_ = zw.Close()
	env := append([]byte{1, 0, 0, 0, 0}, z.Bytes()...)
	binary.BigEndian.PutUint32(env[1:], uint32(z.Len()))
	frames := append(timelineReply()[:1], env)
	if out := r.frames(frames); !bytes.Equal(out, bytes.Join(frames, nil)) {
		t.Fatal("a compressed envelope was changed")
	}
}

// Refused at call start, a timeline ends with Connect's end-of-stream error
// (HTTP 200).
func TestClaudeAITimelineRefused(t *testing.T) {
	f := &interceptortest.Fake{Start: func(*pb.CallStart) *pb.CallVerdict {
		return &pb.CallVerdict{Action: &pb.CallVerdict_Error{Error: &pb.Error{HttpStatus: 403, Message: "Not here."}}}
	}}
	r := newBingRig(t, f, interceptor.Config{})
	r.send(eReqHeaders(false, timelineCall...))
	status, ct, body := immediate(t, r.send(eReqBody(string(convo.ConnectFrame("", pbm(1, "conv"))), true)))
	if status != 200 || ct != "application/connect+proto" || len(body) < 5 || body[0] != 2 {
		t.Fatalf("refused stream %d %s %x", status, ct, body)
	}
	var end struct {
		Error struct{ Code, Message string }
	}
	if json.Unmarshal(body[5:], &end) != nil || end.Error.Code != "permission_denied" || end.Error.Message != "Not here." {
		t.Fatalf("end of stream %s", body[5:])
	}
}

// Observe: the timeline's text and its tool calls are told, nothing held.
func TestClaudeAITimelineObserve(t *testing.T) {
	r := newV2Rig(t, false)
	r.fake.Reply = watchReply
	r.srv.handle(r.st, eReqHeaders(false, timelineCall...))
	r.srv.handle(r.st, eReqBody(string(convo.ConnectFrame("", pbm(1, "conv"))), true))
	r.srv.handle(r.st, eRespHeaders(":status", "200", "content-type", "text/event-stream"))
	frames := timelineReply("The purple elephant.")
	for i, f := range frames {
		r.srv.handle(r.st, eRespBody(f, i == len(frames)-1))
	}
	r.ic.Close()
	if len(r.fake.RepliesSeen()) == 0 {
		t.Fatal("no OnReply in observe")
	}
	if rows := *r.rows; len(rows) == 0 || rows[len(rows)-1].Applied {
		t.Fatalf("rows %+v", rows)
	}
}

// Ours against claude.ai's own Connect errors in the corpus: a unary
// error's status and code, and a stream's end-of-stream error (their
// details are the provider's own).
func TestConnectErrorShapesMatchCorpus(t *testing.T) {
	dirs, err := capture.Cases(corpusRoot)
	if err != nil {
		t.Fatal(err)
	}
	unary, stream := 0, 0
	for _, dir := range dirs {
		c, err := capture.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if c.Request.Host != "claude.ai" || !isConnectRPC(c.Request.Path) {
			continue
		}
		var real struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Error   *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		switch {
		case c.Response.Status >= 400:
			unary++
			dn := denial{status: c.Response.Status, host: c.Request.Host, path: c.Request.Path, reason: "x"}
			var ours struct{ Code, Message string }
			if json.Unmarshal(c.RespBody, &real) != nil || json.Unmarshal(dn.body(), &ours) != nil || ours.Code != real.Code || ours.Message == "" || real.Message == "" {
				t.Errorf("%s: ours %s, the real one %s", c.Name(corpusRoot), dn.body(), c.RespBody)
			}
			if got := c.Response.Headers["content-type"]; got != dn.headers()["content-type"] {
				t.Errorf("%s: content-type %q, ours %q", c.Name(corpusRoot), got, dn.headers()["content-type"])
			}
		case bytes.Contains(c.RespBody, []byte(`"error"`)):
			var end []byte
			for i := 0; i+5 <= len(c.RespBody); {
				n := int(binary.BigEndian.Uint32(c.RespBody[i+1:]))
				if c.RespBody[i]&2 != 0 {
					end = c.RespBody[i+5 : i+5+n]
				}
				i += 5 + n
			}
			stream++
			dn := denial{status: 404, host: c.Request.Host, path: c.Request.Path, reason: "x", stream: true}
			ourEnd := dn.connectEnd()
			var ours struct {
				Error struct{ Code, Message string }
			}
			if json.Unmarshal(end, &real) != nil || real.Error == nil || json.Unmarshal(ourEnd[5:], &ours) != nil || ourEnd[0] != 2 ||
				ours.Error.Code != real.Error.Code || dn.wireStatus() != c.Response.Status {
				t.Errorf("%s: ours %s, the real one %s", c.Name(corpusRoot), ourEnd[5:], end)
			}
		}
	}
	if unary == 0 || stream == 0 {
		t.Fatalf("%d unary and %d stream Connect errors in the corpus; want one of each", unary, stream)
	}
}
