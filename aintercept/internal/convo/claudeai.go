package convo

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// claude.ai (the browser and the Claude desktop app): one message model, two
// protocols, chosen by path (docs/INTERCEPTOR.md, "claude.ai").
//
//   - Connect-RPC (anthropic.bard.api.v1alpha.ConversationService), binary
//     protobuf without a schema: a turn is a PerformAction (unary) whose send
//     action carries the new prompt and its attachments; the reply streams on
//     the conversation's StreamTimeline (timeline.go), a separate call.
//   - REST: POST …/chat_conversations/<id>/completion (and retry_completion),
//     JSON, with the reply as Anthropic Messages events on the same call.
//
// The server keeps the conversation either way, so a request carries only
// what's new (every message in it is new, Chained), and a message's id is
// claude.ai's own: the same on every call, pod and window that sees it.

// claude.ai's formats.
const (
	// FormatClaudeAIRPC is a PerformAction: a send (the prompt and its
	// attachments) or a control response (an answer to a tool's question, a
	// permission decision); other actions carry no message.
	FormatClaudeAIRPC = "claude_ai_rpc"
	// FormatClaudeAITimeline is a StreamTimeline: no message in the request;
	// its reply is the conversation's timeline (timeline.go).
	FormatClaudeAITimeline = "claude_ai_timeline"
	// FormatClaudeAIREST is the REST completion (and retry_completion) and
	// tool_approval calls; a completion's reply is Anthropic Messages events.
	FormatClaudeAIREST = "claude_ai_completion"
)

// claudeAIFormat is a claude.ai endpoint's format ("" for any other).
func claudeAIFormat(path string) string {
	if strings.HasPrefix(path, "/claudeai-rpc/") {
		switch {
		case strings.HasSuffix(path, ".ConversationService/PerformAction"):
			return FormatClaudeAIRPC
		case strings.HasSuffix(path, ".ConversationService/StreamTimeline"):
			return FormatClaudeAITimeline
		}
		return ""
	}
	// /api/organizations/<org>/chat_conversations/<id>/<endpoint>
	p := strings.Split(strings.Trim(path, "/"), "/")
	if len(p) == 6 && p[0] == "api" && p[1] == "organizations" && p[3] == "chat_conversations" {
		switch p[5] {
		case "completion", "retry_completion", "tool_approval":
			return FormatClaudeAIREST
		}
	}
	return ""
}

// ClaudeAI reports whether a format is one of claude.ai's.
func ClaudeAI(format string) bool {
	return format == FormatClaudeAIRPC || format == FormatClaudeAITimeline || format == FormatClaudeAIREST
}

// The PerformAction fields AIntercept reads (verified on real traffic;
// docs/INTERCEPTOR.md). Field 1 of the request is the context; exactly one
// other field is the action.
const (
	rpcActionSend    = 2 // a send: {1 user message id, 2 assistant message id, 3 prompt, 4 files, 15 inline text attachments, 7/57 {2 model}, 35/37 device signatures}
	rpcActionControl = 4 // a control response: {1 control request id, 2 {1 [{1 key, 2 value}]}, 3 tool_use id}
	// Device-signed attestations on a send: the desktop app signs its first
	// send after it opens a conversation. A Replace leaves them as sent:
	// checked live, the server takes the replaced prompt, and the
	// device-signing step and the next turn work.
	rpcSendSignedA = 35
	rpcSendSignedB = 37
)

// parseClaudeAIRPC reads a PerformAction body.
func (b *builder) parseClaudeAIRPC(r *Request) bool {
	fs, err := pbFields(r.Body)
	if err != nil {
		return false
	}
	for _, f := range fs {
		if f.Type != pbLen {
			continue
		}
		switch f.Num {
		case rpcActionSend:
			b.rpcSend(r, f.Val)
		case rpcActionControl:
			b.rpcControl(f.Val)
		}
	}
	return true
}

// rpcSend is a send's message: the user's, with the prompt, its inline text
// attachments and its files (by reference: they were uploaded before), id'd
// by claude.ai's id for it.
func (b *builder) rpcSend(r *Request, send []byte) {
	r.Reply = pbString(send, 2)
	var parts []Part
	if v, ok := pbGet(send, 3); ok && len(v) > 0 {
		p := b.text(string(v), Span{})
		p.set = func(body []byte, s string) ([]byte, error) {
			return pbSet(body, []pbStep{{rpcActionSend, 0}, {3, 0}}, []byte(s))
		}
		parts = append(parts, p)
	}
	for _, a := range pbAll(send, 15) {
		text, _ := pbGet(a, 4)
		parts = append(parts, b.media("text/plain", string(text), false, "", Span{}))
	}
	for _, f := range pbAll(send, 4) {
		p := b.media("", "", false, pbString(f, 1), Span{})
		if n, ok := pbUint(f, 3); ok {
			p.Size = int(n)
		}
		parts = append(parts, p)
	}
	b.addID(RoleUser, pbString(send, 1), parts...)
}

// rpcControl is a control response: the answer to a tool call that asked
// the user (AskUserQuestion: the answers, as a JSON object) or asked for
// permission (the decision). Either is the tool call's result.
func (b *builder) rpcControl(c []byte) {
	kvs := pbAll(mustGet(c, 2), 1)
	answers := map[string]string{}
	var keys []string
	decision := -1
	for i, kv := range kvs {
		k, v := pbString(kv, 1), pbString(kv, 2)
		switch k {
		case "decision":
			decision = i
		case "tool_use_id":
		default:
			answers[k] = v
			keys = append(keys, k)
		}
	}
	at := func(i int) []pbStep { return []pbStep{{rpcActionControl, 0}, {2, 0}, {1, i}, {2, 0}} }
	var p Part
	switch {
	case decision >= 0:
		p = b.result(pbString(c, 3), pbString(kvs[decision], 2))
		p.set = func(body []byte, s string) ([]byte, error) {
			if s != DecisionDeny {
				return nil, fmt.Errorf("a permission decision can only become %q", DecisionDeny)
			}
			return rpcDeny(body, decision)
		}
	case len(keys) > 0:
		js, _ := json.Marshal(answers)
		p = b.result(pbString(c, 3), string(js))
		p.set = func(body []byte, s string) ([]byte, error) {
			var now map[string]string
			if err := json.Unmarshal([]byte(s), &now); err != nil || len(now) != len(answers) {
				return nil, errors.New("answers come back as a JSON object of the same questions")
			}
			for i, kv := range kvs {
				k := pbString(kv, 1)
				if _, ok := answers[k]; !ok {
					continue
				}
				v, ok := now[k]
				if !ok {
					return nil, fmt.Errorf("no answer for %q", k)
				}
				var err error
				if body, err = pbSet(body, at(i), []byte(v)); err != nil {
					return nil, err
				}
			}
			return body, nil
		}
	default:
		return
	}
	b.addID(RoleTool, pbString(c, 1), p)
}

// DecisionDeny is a permission decision that refuses the tool: what a
// Replace of a decision's text can make it. claude.ai's control responses
// (captured): Decline sends decision deny with field 5 = 2; Allow once,
// allow with 5 = 1 and 7 = 1; Always allow, always. REST's tool_approval
// sends is_approved instead.
const DecisionDeny = "deny"

// rpcDecline is field 5 of a Decline (rpcDeny).
const rpcDecline = 2

// rpcDeny rewrites a control response's decision (the kv at index decision)
// as a Decline is sent: decision deny, field 5 = 2, field 7 (allow's) gone.
// Every other byte is as sent.
func rpcDeny(body []byte, decision int) ([]byte, error) {
	found := false
	out, err := pbMap(body, func(num, typ, nth int, act []byte) ([]byte, bool, error) {
		if num != rpcActionControl || typ != pbLen || nth != 0 {
			return act, true, nil
		}
		return kept(pbMap(act, func(num, typ, nth int, resp []byte) ([]byte, bool, error) {
			if num != 2 || typ != pbLen || nth != 0 {
				return resp, true, nil
			}
			found = true
			has5 := false
			r, err := pbMap(resp, func(num, typ, nth int, v []byte) ([]byte, bool, error) {
				switch {
				case num == 1 && nth == decision && typ == pbLen:
					return kept(pbSet(v, []pbStep{{2, 0}}, []byte(DecisionDeny)))
				case num == 5 && typ == pbVarint:
					has5 = true
					return pbEncodeVarint(rpcDecline), true, nil
				case num == 7:
					return nil, false, nil
				}
				return v, true, nil
			})
			if err == nil && !has5 {
				r = binary.AppendUvarint(binary.AppendUvarint(r, 5<<3|pbVarint), rpcDecline)
			}
			return r, true, err
		}))
	})
	if err == nil && !found {
		err = errors.New("no decision to rewrite")
	}
	return out, err
}

// result is a tool result part: the answer to call id.
func (b *builder) result(id, text string) Part {
	p := b.fill(Part{Kind: KindToolResult, CallID: id, Size: len(text), content: text})
	return p
}

func mustGet(b []byte, path ...int) []byte {
	v, _ := pbGet(b, path...)
	return v
}

// addID appends a message with claude.ai's own id for it.
func (b *builder) addID(role Role, id string, parts ...Part) {
	if len(parts) == 0 {
		return
	}
	b.add(role, Span{}, parts...)
	b.msgs[len(b.msgs)-1].ID = id
}

// parseClaudeAIREST reads a completion, retry_completion or tool_approval
// body: the prompt, its attachments (text extracted in the browser) and its
// files (uploaded before, by id), or an approval of a tool call.
func (b *builder) parseClaudeAIREST(r *Request, top map[string]value) bool {
	if id, ok := top["tool_use_id"].str(); ok && top["is_approved"].kind() != 0 { // tool_approval
		v := top["is_approved"]
		decision := DecisionAllow
		if v.kind() == 'f' {
			decision = DecisionDeny
		}
		p := b.result(id, decision)
		p.set = func(body []byte, s string) ([]byte, error) {
			if s != DecisionDeny {
				return nil, fmt.Errorf("a permission decision can only become %q", DecisionDeny)
			}
			return spliceAt(body, v.span, []byte("false")), nil
		}
		b.addID(RoleTool, id+":approval", p)
		return true
	}
	var turn struct {
		Turn struct {
			Human     string `json:"human_message_uuid"`
			Assistant string `json:"assistant_message_uuid"`
		} `json:"turn_message_uuids"`
	}
	_ = json.Unmarshal(r.Body, &turn)
	r.Prev, _ = top["parent_message_uuid"].str()
	r.Reply = turn.Turn.Assistant
	var parts []Part
	if v := top["prompt"]; v.kind() == '"' {
		if s, _ := v.str(); s != "" {
			p := b.text(s, v.span)
			span := v.span
			p.set = func(body []byte, s string) ([]byte, error) { return spliceAt(body, span, jsonString(s)), nil }
			parts = append(parts, p)
		}
	}
	if els, ok := elements(top["attachments"]); ok {
		for _, e := range els {
			m, _ := members(e)
			text, _ := m["extracted_content"].str()
			mt, _ := m["file_type"].str()
			if mt == "" || !strings.Contains(mt, "/") {
				mt = "text/plain"
			}
			parts = append(parts, b.media(mt, text, false, "", e.span))
		}
	}
	if els, ok := elements(top["files"]); ok {
		for _, e := range els {
			id, ok := e.str()
			if !ok {
				m, _ := members(e)
				id, _ = m["file_uuid"].str()
			}
			parts = append(parts, b.media("", "", false, id, e.span))
		}
	}
	b.addID(RoleUser, turn.Turn.Human, parts...)
	return true
}

// DecisionAllow is an approval's decision text when it allows the tool.
const DecisionAllow = "allow"

// spliceAt is b with span replaced by with.
func spliceAt(b []byte, s Span, with []byte) []byte {
	return slices.Concat(b[:s.Start], with, b[s.End:])
}

// applyOwn applies edits to a claude.ai request, each by its part's own
// setter, in order.
func (r Request) applyOwn(edits []Edit) ([]byte, error) {
	// Spans move as earlier edits change lengths: apply from the end.
	slices.SortStableFunc(edits, func(a, b Edit) int {
		pa, pb := r.Messages[a.Message].Parts[a.Part].Span, r.Messages[b.Message].Parts[b.Part].Span
		return pb.Start - pa.Start
	})
	body := slices.Clone(r.Body)
	for _, e := range edits {
		if e.Message < 0 || e.Message >= len(r.Messages) || e.Part < 0 || e.Part >= len(r.Messages[e.Message].Parts) {
			return nil, fmt.Errorf("no part %d of message %d", e.Part, e.Message)
		}
		p := r.Messages[e.Message].Parts[e.Part]
		if p.set == nil {
			return nil, fmt.Errorf("a %s part can't be replaced", p.Kind)
		}
		var err error
		if body, err = p.set(body, e.Content); err != nil {
			return nil, err
		}
	}
	if r.Format == FormatClaudeAIREST && !json.Valid(body) {
		return nil, errors.New("the edited request isn't valid JSON")
	}
	return body, nil
}

// ModelOf is the model a claude.ai send names ("" when it names none, or for
// any other request): for OnCallStart, whose summary reads JSON bodies only.
func ModelOf(host, path string, plain []byte) string {
	if !claudeAIHost(host) || claudeAIFormat(path) != FormatClaudeAIRPC {
		return ""
	}
	send, ok := pbGet(plain, rpcActionSend)
	if !ok {
		return ""
	}
	for _, f := range []int{57, 7} {
		if m := pbString(send, f, 2); m != "" {
			return m
		}
	}
	return ""
}
