package interceptor_test

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	pb "github.com/Blink-Build-Studios/aintercept/aintercept/interceptor/v2"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/convo"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor/interceptortest"
)

// Answers that can't change anything (docs/INTERCEPTOR.md): recorded, not
// applied, with why, and counted.

// A tool the provider runs: a Replace or Respond on it is advisory.
func TestV2AdvisoryToolCall(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		t.Run(mode, func(t *testing.T) {
			f := &interceptortest.Fake{Tool: toolAnswer(replaced(`{"q":"x"}`))}
			var rw rows
			c := interceptortest.NewClient(t, f, interceptor.Config{Content: true, Deadline: 5 * time.Second}, rw.add)
			tc := convo.ToolCall{ID: "toolu_1", Name: "Bash", Arguments: `{"q":"weather"}`, Advisory: true}
			if mode == "enforce" {
				if d := c.DecideToolCall(context.Background(), call, tc); d.Action != interceptor.Allow {
					t.Fatalf("decision %+v, want Allow", d)
				}
			} else {
				c.ObserveToolCall(call, tc)
			}
			c.Close()
			got := rw.all()
			if len(got) != 1 || got[0].Applied || got[0].Reason != interceptor.ReasonAdvisory || got[0].Action != "replace" || got[0].Callback != "tool_call" {
				t.Fatalf("rows %+v", got)
			}
			if n := c.Stats().NotApplied["tool_call:advisory"]; n != 1 {
				t.Fatalf("not_applied %v", c.Stats().NotApplied)
			}
		})
	}
}

func pbm(kv ...any) []byte {
	var out []byte
	for i := 0; i < len(kv); i += 2 {
		num := kv[i].(int)
		switch v := kv[i+1].(type) {
		case int:
			out = binary.AppendUvarint(out, uint64(num)<<3)
			out = binary.AppendUvarint(out, uint64(v))
		case string:
			out = binary.AppendUvarint(out, uint64(num)<<3|2)
			out = binary.AppendUvarint(out, uint64(len(v)))
			out = append(out, v...)
		case []byte:
			out = binary.AppendUvarint(out, uint64(num)<<3|2)
			out = binary.AppendUvarint(out, uint64(len(v)))
			out = append(out, v...)
		}
	}
	return out
}

const performAction = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/PerformAction"

func claudeSend(t *testing.T, signed bool) convo.Request {
	t.Helper()
	send := []any{1, "11111111-1111-4111-8111-111111111111", 2, "22222222-2222-4222-8222-222222222222", 3, "I'm a silly rabbit"}
	if signed {
		send = append(send, 35, pbm(1, "55555555-5555-4555-8555-555555555555", 2, pbm(1, "k", 2, "sig")))
	}
	r, ok := convo.Parse("claude.ai", performAction, pbm(1, pbm(2, "conv"), 2, pbm(send...)))
	if !ok {
		t.Fatal("not parsed")
	}
	return r
}

// claude.ai: a send's id is claude.ai's; a Replace of a plain send applies,
// of a device-signed one is recorded with reason signed.
func TestV2ClaudeAISend(t *testing.T) {
	f := &interceptortest.Fake{Request: replaceText("I'm a silly rabbit", "tricks")}
	var rw rows
	c := interceptortest.NewClient(t, f, interceptor.Config{Content: true, Deadline: 5 * time.Second}, rw.add)
	defer c.Close()
	d := c.DecideRequest(context.Background(), call, claudeSend(t, false))
	if d.Action != interceptor.Replace {
		t.Fatalf("plain send: %+v", d)
	}
	if r, _ := convo.Parse("claude.ai", performAction, d.Payload); r.Messages[0].Parts[0].Text != "tricks" {
		t.Fatalf("replaced prompt %q", r.Messages[0].Parts[0].Text)
	}
	_, reqs, _ := f.Snapshot()
	if m := reqs[0].GetMessages()[0]; m.GetId() != "11111111-1111-4111-8111-111111111111" || !reqs[0].GetChained() || reqs[0].GetFormat() != "claude_ai_rpc" {
		t.Fatalf("message %v", reqs[0])
	}
	if got := rw.all(); len(got) != 1 || !got[0].Applied {
		t.Fatalf("plain send rows %+v", got)
	}

	rw = rows{}
	c2 := interceptortest.NewClient(t, f, interceptor.Config{Content: true, Deadline: 5 * time.Second}, rw.add)
	defer c2.Close()
	if d := c2.DecideRequest(context.Background(), call, claudeSend(t, true)); d.Action != interceptor.Allow {
		t.Fatalf("signed send: %+v, want Allow", d)
	}
	if got := rw.all(); len(got) != 1 || got[0].Applied || got[0].Reason != interceptor.ReasonSigned || got[0].Action != "replace" {
		t.Fatalf("signed send rows %+v", got)
	}
	if c2.Stats().NotApplied["request:signed"] != 1 {
		t.Fatalf("not_applied %v", c2.Stats().NotApplied)
	}

	// An Error on a signed send applies: it never goes upstream.
	f2 := &interceptortest.Fake{Request: func(*pb.RequestMessages) *pb.RequestVerdict {
		return &pb.RequestVerdict{Error: &pb.Error{HttpStatus: 403, Message: "no"}}
	}}
	c3 := interceptortest.NewClient(t, f2, interceptor.Config{Content: true, Deadline: 5 * time.Second}, nil)
	defer c3.Close()
	if d := c3.DecideRequest(context.Background(), call, claudeSend(t, true)); d.Action != interceptor.Refuse {
		t.Fatalf("error on a signed send: %+v", d)
	}
}
