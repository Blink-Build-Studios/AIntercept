package convo

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// claude.ai: the Connect-RPC PerformAction and the REST completion (the
// field numbers are real traffic's, docs/INTERCEPTOR.md; content synthetic).

const (
	rpcPath    = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/PerformAction"
	tlPath     = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/StreamTimeline"
	restPath   = "/api/organizations/org-1/chat_conversations/conv-1/completion"
	userMsgID  = "11111111-1111-4111-8111-111111111111"
	replyMsgID = "22222222-2222-4222-8222-222222222222"
)

// pbm builds a message from fields: ints are varints, strings and []byte
// length-delimited, in pairs (number, value).
func pbm(kv ...any) []byte {
	var out []byte
	for i := 0; i < len(kv); i += 2 {
		num := kv[i].(int)
		switch v := kv[i+1].(type) {
		case int:
			out = binary.AppendUvarint(out, uint64(num)<<3)
			out = binary.AppendUvarint(out, uint64(v))
		case string:
			out = pbAppend(out, num, pbLen, []byte(v))
		case []byte:
			out = pbAppend(out, num, pbLen, v)
		}
	}
	return out
}

func rpcContext() []byte {
	return pbm(1, pbm(1, "sess-aaaaaaaaaaaaaaaaa", 2, 3), 2, "33333333-3333-4333-8333-333333333333", 3, 3, 15, strings.Repeat("h", 32))
}

func rpcSendBody(prompt string, extra ...any) []byte {
	send := append([]any{1, userMsgID, 2, replyMsgID, 3, prompt, 12, "Etc/UTC", 57, pbm(2, "claude-opus-5-5")}, extra...)
	return pbm(1, rpcContext(), 2, pbm(send...))
}

func TestPBSetReencodesLengths(t *testing.T) {
	inner := pbm(1, "short", 2, 7)
	b := pbm(1, pbm(3, inner, 4, "keep"), 5, "after")
	long := strings.Repeat("x", 300) // crosses the one-byte length
	out, err := pbSet(b, []pbStep{{1, 0}, {3, 0}, {1, 0}}, []byte(long))
	if err != nil {
		t.Fatal(err)
	}
	if got := pbString(out, 1, 3, 1); got != long {
		t.Fatalf("set value %d bytes", len(got))
	}
	if pbString(out, 1, 4) != "keep" || pbString(out, 5) != "after" {
		t.Fatal("siblings changed")
	}
	if n, _ := pbUint(out, 1, 3, 2); n != 7 {
		t.Fatal("varint sibling changed")
	}
	// Unchanged: byte for byte.
	same, _ := pbMap(b, func(num, typ, nth int, v []byte) ([]byte, bool, error) { return v, true, nil })
	if !bytes.Equal(same, b) {
		t.Fatal("an unchanged message isn't byte for byte")
	}
	if _, err := pbFields([]byte{0x0a, 0x05, 'x'}); err == nil {
		t.Fatal("a truncated field parsed")
	}
}

func TestClaudeAIRPCSend(t *testing.T) {
	body := rpcSendBody("what is the capital of France?",
		15, pbm(2, 9, 3, "txt", 4, "pasted text"),
		4, pbm(1, "44444444-4444-4444-8444-444444444444", 2, "notes.pdf", 3, 1234))
	r, ok := Parse("claude.ai", rpcPath, body)
	if !ok {
		t.Fatal("not ok")
	}
	if r.Format != FormatClaudeAIRPC || !r.Chained || r.Reply != replyMsgID || len(r.New) != 1 {
		t.Fatalf("request: %+v", r)
	}
	m := r.Messages[0]
	if m.Role != RoleUser || m.ID != userMsgID || len(m.Parts) != 3 {
		t.Fatalf("message: %+v", m)
	}
	if p := m.Parts[0]; p.Kind != KindText || p.Text != "what is the capital of France?" {
		t.Fatalf("prompt: %+v", p)
	}
	if p := m.Parts[1]; p.Kind != KindMedia || p.MediaType != "text/plain" || string(p.Content()) != "pasted text" {
		t.Fatalf("inline attachment: %+v", p)
	}
	if p := m.Parts[2]; p.Kind != KindMedia || p.URL != "44444444-4444-4444-8444-444444444444" || p.Size != 1234 || p.Content() != nil {
		t.Fatalf("file: %+v", p)
	}
	if ids := r.IDs("seed"); ids[0] != userMsgID {
		t.Fatalf("id %q, want claude.ai's", ids[0])
	}
	if ModelOf("claude.ai", rpcPath, body) != "claude-opus-5-5" {
		t.Fatal("model")
	}

	// Replace: the prompt in place, lengths re-encoded, every other field as sent.
	out, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: "what is the capital of [redacted]? " + strings.Repeat("y", 200)}})
	if err != nil {
		t.Fatal(err)
	}
	r2, ok := Parse("claude.ai", rpcPath, out)
	if !ok || !strings.HasPrefix(r2.Messages[0].Parts[0].Text, "what is the capital of [redacted]?") {
		t.Fatalf("replaced: %+v", r2.Messages)
	}
	if !bytes.Equal(mustGet(out, 1), mustGet(body, 1)) || !bytes.Equal(mustGet(out, 2, 15), mustGet(body, 2, 15)) || !bytes.Equal(mustGet(out, 2, 4), mustGet(body, 2, 4)) {
		t.Fatal("bytes outside the prompt changed")
	}
	if _, err := r.Apply([]Edit{{Message: 0, Part: 1, Content: "x"}}); err == nil {
		t.Fatal("an attachment was replaced")
	}

	// Respond, rewritten: the prompt asks for exactly the text.
	rw, err := r.Rewrite("No.")
	if err != nil {
		t.Fatal(err)
	}
	r3, _ := Parse("claude.ai", rpcPath, rw)
	if r3.Messages[0].Parts[0].Text != RespondInstruction+"No." {
		t.Fatalf("rewritten: %q", r3.Messages[0].Parts[0].Text)
	}
}

// A device-signed send (the desktop app's first send after it opens a
// conversation) is replaced like any: its signatures (fields 35 and 37) go
// as sent. Checked live: the device-signing step and the next turn work.
func TestClaudeAIRPCSignedSend(t *testing.T) {
	sig := pbm(1, "55555555-5555-4555-8555-555555555555", 2, pbm(1, "key", 2, strings.Repeat("s", 64)))
	for _, body := range [][]byte{
		rpcSendBody("hi there", 35, sig, 37, sig),
		readCase(t, "rpc-send-signed"), // the real shape, anonymized
	} {
		r, ok := Parse("claude.ai", rpcPath, body)
		if !ok || len(r.Messages) != 1 || r.Messages[0].Parts[0].Kind != KindText {
			t.Fatalf("signed send: ok %v %+v", ok, r.Messages)
		}
		out, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: "[redacted]"}})
		if err != nil {
			t.Fatal(err)
		}
		if r2, _ := Parse("claude.ai", rpcPath, out); r2.Messages[0].Parts[0].Text != "[redacted]" {
			t.Fatalf("replaced: %q", r2.Messages[0].Parts[0].Text)
		}
		for _, f := range []int{1} {
			if !bytes.Equal(mustGet(out, f), mustGet(body, f)) {
				t.Fatal("the context changed")
			}
		}
		for _, f := range []int{rpcSendSignedA, rpcSendSignedB} {
			if !bytes.Equal(bytes.Join(pbAll(mustGet(out, rpcActionSend), f), nil), bytes.Join(pbAll(mustGet(body, rpcActionSend), f), nil)) {
				t.Fatalf("signature field %d changed", f)
			}
		}
	}
}

func readCase(t *testing.T, c string) []byte {
	t.Helper()
	b, err := os.ReadFile("../events/testdata/captures/anthropic/claude-desktop/" + c + "/request-body.bin")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClaudeAIRPCOtherActions(t *testing.T) {
	for _, body := range [][]byte{
		pbm(1, rpcContext(), 15, pbm(1, pbm(12, "Etc/UTC"))), // composer state
		pbm(1, rpcContext(), 3, pbm(2, 1)),                   // interrupt
		pbm(1, rpcContext(), 21, pbm(1, "x")),                // device-sign response
	} {
		r, ok := Parse("claude.ai", rpcPath, body)
		if !ok || len(r.New) != 0 || len(r.Messages) != 0 {
			t.Fatalf("action without a message: ok %v %+v", ok, r)
		}
	}
	if r, ok := Parse("claude.ai", tlPath, ConnectFrame("", pbm(1, "conv"))); !ok || r.Format != FormatClaudeAITimeline || len(r.New) != 0 {
		t.Fatalf("StreamTimeline: ok %v %+v", ok, r)
	}
}

func kvp(k, v string) []byte { return pbm(1, k, 2, v) }

func TestClaudeAIRPCControlResponse(t *testing.T) {
	// AskUserQuestion's answers: the tool call's result, a JSON object.
	body := pbm(1, rpcContext(), 4, pbm(1, "66666666-6666-4666-8666-666666666666",
		2, pbm(1, kvp("q0", "Paris"), 1, kvp("q1", "yes")), 3, "toolu_ask"))
	r, ok := Parse("claude.ai", rpcPath, body)
	if !ok || len(r.Messages) != 1 {
		t.Fatalf("ok %v %+v", ok, r)
	}
	m := r.Messages[0]
	p := m.Parts[0]
	if m.Role != RoleTool || m.ID != "66666666-6666-4666-8666-666666666666" || p.Kind != KindToolResult || p.CallID != "toolu_ask" {
		t.Fatalf("answers: %+v", m)
	}
	var got map[string]string
	if json.Unmarshal([]byte(p.Text), &got) != nil || got["q0"] != "Paris" || got["q1"] != "yes" {
		t.Fatalf("answers text %q", p.Text)
	}
	out, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: `{"q0":"[redacted]","q1":"yes"}`}})
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := Parse("claude.ai", rpcPath, out)
	_ = json.Unmarshal([]byte(r2.Messages[0].Parts[0].Text), &got)
	if got["q0"] != "[redacted]" {
		t.Fatalf("replaced answers %q", r2.Messages[0].Parts[0].Text)
	}

	// A permission decision: its text is the decision; it can become a denial, nothing else.
	body = pbm(1, rpcContext(), 4, pbm(1, "77777777-7777-4777-8777-777777777777",
		2, pbm(1, kvp("decision", "always"), 1, kvp("tool_use_id", "toolu_x"), 5, 1), 3, "toolu_x"))
	r, _ = Parse("claude.ai", rpcPath, body)
	if p := r.Messages[0].Parts[0]; p.Kind != KindToolResult || p.Text != "always" || p.CallID != "toolu_x" {
		t.Fatalf("decision: %+v", p)
	}
	if _, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: "once"}}); err == nil {
		t.Fatal("a decision became something other than a denial")
	}
	out, err = r.Apply([]Edit{{Message: 0, Part: 0, Content: DecisionDeny}})
	if err != nil {
		t.Fatal(err)
	}
	if r2, _ := Parse("claude.ai", rpcPath, out); r2.Messages[0].Parts[0].Text != DecisionDeny {
		t.Fatalf("denied: %q", r2.Messages[0].Parts[0].Text)
	}
}

func TestClaudeAIREST(t *testing.T) {
	body := `{"prompt":"hello there","parent_message_uuid":"prev-1","timezone":"Etc/UTC","model":"claude-opus-5-5",` +
		`"attachments":[{"file_name":"a.txt","file_type":"text/plain","file_size":5,"extracted_content":"hello"}],` +
		`"files":["file-1"],"turn_message_uuids":{"human_message_uuid":"` + userMsgID + `","assistant_message_uuid":"` + replyMsgID + `"},"tools":[]}`
	r, ok := Parse("claude.ai", restPath, []byte(body))
	if !ok || r.Format != FormatClaudeAIREST || !r.Chained || r.Prev != "prev-1" || r.Reply != replyMsgID {
		t.Fatalf("ok %v %+v", ok, r)
	}
	m := r.Messages[0]
	if m.ID != userMsgID || len(m.Parts) != 3 || m.Parts[0].Text != "hello there" || string(m.Parts[1].Content()) != "hello" || m.Parts[2].URL != "file-1" {
		t.Fatalf("message: %+v", m)
	}
	out, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: "[redacted] there"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(body, `"hello there"`, `"[redacted] there"`, 1); string(out) != want {
		t.Fatalf("replaced:\n%s\nwant\n%s", out, want)
	}
	// retry_completion: no new message.
	if r, ok := Parse("claude.ai", strings.Replace(restPath, "/completion", "/retry_completion", 1), []byte(`{"timezone":"Etc/UTC"}`)); !ok || len(r.New) != 0 {
		t.Fatalf("retry: ok %v %+v", ok, r)
	}
	// tool_approval: the decision, which can become a denial.
	ap := `{"tool_use_id":"toolu_y","is_approved":true,"params":{"tools":[]}}`
	r, ok = Parse("claude.ai", strings.Replace(restPath, "/completion", "/tool_approval", 1), []byte(ap))
	if !ok || r.Messages[0].Parts[0].Text != DecisionAllow || r.Messages[0].Parts[0].CallID != "toolu_y" {
		t.Fatalf("approval: ok %v %+v", ok, r)
	}
	out, err = r.Apply([]Edit{{Message: 0, Part: 0, Content: DecisionDeny}})
	if err != nil || !strings.Contains(string(out), `"is_approved":false`) {
		t.Fatalf("denied: %s %v", out, err)
	}
}

// A denial is written as claude.ai's own Decline is (the corpus's real
// shapes): decision deny, field 5 = 2, no field 7. Allow once sends allow,
// 5 = 1, 7 = 1; Always allow, always.
func TestClaudeAIDenialIsTheDeclineShape(t *testing.T) {
	read := func(c string) []byte {
		b, err := os.ReadFile("../events/testdata/captures/anthropic/claude-desktop/" + c + "/request-body.bin")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	decision := func(body []byte) (word string, f5 uint64, has5, has7 bool) {
		c, _ := pbGet(body, rpcActionControl, 2)
		for _, kv := range pbAll(c, 1) {
			if pbString(kv, 1) == "decision" {
				word = pbString(kv, 2)
			}
		}
		f5, has5 = pbUint(c, 5)
		return word, f5, has5, pbHas(c, 7)
	}
	if w, f5, _, has7 := decision(read("rpc-control-deny")); w != DecisionDeny || f5 != 2 || has7 {
		t.Fatalf("the captured Decline is %q, 5=%d, 7 present %v", w, f5, has7)
	}
	allow := read("rpc-control-allow-once")
	if w, f5, _, has7 := decision(allow); w != "allow" || f5 != 1 || !has7 {
		t.Fatalf("the captured Allow once is %q, 5=%d, 7 present %v", w, f5, has7)
	}
	for _, body := range [][]byte{allow, read("rpc-control-decision")} { // Allow once; Always allow
		r, ok := Parse("claude.ai", rpcPath, body)
		if !ok || len(r.Messages) != 1 {
			t.Fatal("not a control response")
		}
		out, err := r.Apply([]Edit{{Message: 0, Part: 0, Content: DecisionDeny}})
		if err != nil {
			t.Fatal(err)
		}
		if w, f5, has5, has7 := decision(out); w != DecisionDeny || !has5 || f5 != 2 || has7 {
			t.Fatalf("denied: %q, 5=%d (present %v), 7 present %v; want Decline's shape", w, f5, has5, has7)
		}
		if !bytes.Equal(mustGet(out, 1), mustGet(body, 1)) || pbString(out, rpcActionControl, 3) != pbString(body, rpcActionControl, 3) {
			t.Fatal("bytes outside the decision changed")
		}
	}
}
