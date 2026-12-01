package convo

import (
	"bytes"
	"strings"
	"testing"
)

// Tool calls the provider runs (docs/INTERCEPTOR.md, "Answers that can't
// change anything"): told to OnToolCall as advisory, released as they came
// whatever the answer.

var anthropicServerTool = []wireEvent{
	{"message_start", `{"type":"message_start","message":{"id":"msg_s","type":"message","role":"assistant","model":"m-1","content":[]}}`},
	{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`},
	{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"weather\"}"}}`},
	{"content_block_stop", `{"type":"content_block_stop","index":0}`},
	{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]}}`},
	{"content_block_stop", `{"type":"content_block_stop","index":1}`},
	{"message_stop", `{"type":"message_stop"}`},
}

var responsesHostedTool = []wireEvent{
	{"response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_h","object":"response","status":"in_progress","output":[]}}`},
	{"response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`},
	{"response.web_search_call.completed", `{"type":"response.web_search_call.completed","sequence_number":2,"output_index":0,"item_id":"ws_1"}`},
	{"response.output_item.done", `{"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"weather"}}}`},
	{"response.completed", `{"type":"response.completed","sequence_number":4,"response":{"id":"resp_h","object":"response","status":"completed","output":[]}}`},
}

func changeEverything(got *[]ToolCall) func(ToolCall) Answer {
	return func(tc ToolCall) Answer {
		*got = append(*got, tc)
		return Answer{Verdict: Replace, Arguments: `{"changed":true}`}
	}
}

func TestAdvisoryToolCallsAnthropic(t *testing.T) {
	var got []ToolCall
	out, _, _ := run(t, FormatAnthropic, false, anthropicServerTool, changeEverything(&got))
	if !bytes.Equal(out, raws(anthropicServerTool)) {
		t.Fatal("an advisory tool call was changed")
	}
	if len(got) != 1 || !got[0].Advisory || got[0].ID != "srvtoolu_1" || got[0].Name != "web_search" || got[0].Arguments != `{"query":"weather"}` {
		t.Fatalf("told %+v", got)
	}
	// A client tool still isn't advisory.
	got = nil
	_, _, _ = run(t, FormatAnthropic, false, anthropicTool, accept(&got))
	if len(got) != 1 || got[0].Advisory {
		t.Fatalf("client tool %+v", got)
	}
}

func TestAdvisoryToolCallsResponses(t *testing.T) {
	var got []ToolCall
	out, _, _ := run(t, FormatResponses, false, responsesHostedTool, changeEverything(&got))
	if !bytes.Equal(out, raws(responsesHostedTool)) {
		t.Fatal("an advisory tool call was changed")
	}
	if len(got) != 1 || !got[0].Advisory || got[0].Name != "web_search_call" || !strings.Contains(got[0].Arguments, `"query":"weather"`) {
		t.Fatalf("told %+v", got)
	}
}

func TestAdvisoryToolCallsWholeBody(t *testing.T) {
	body := []byte(`{"id":"msg_w","type":"message","role":"assistant","content":[{"type":"server_tool_use","id":"srvtoolu_2","name":"web_fetch","input":{"url":"u"}},{"type":"text","text":"done"}]}`)
	var got []ToolCall
	out, _, err := DecideBody(FormatAnthropic, body, Deciders{ToolCall: changeEverything(&got)})
	if err != nil || !bytes.Equal(out, body) || len(got) != 1 || !got[0].Advisory {
		t.Fatalf("whole body: %s %+v %v", out, got, err)
	}
}

// claude.ai's REST reply is Anthropic Messages events (unverified: no
// capture holds one; synthetic, in the API's shape): its text blocks are
// named from the request's assistant message id, and every tool is the
// server's.
func TestClaudeAIRESTReply(t *testing.T) {
	evs := append([]wireEvent{}, anthropicTool...)
	var tools []ToolCall
	var asked []TextPiece
	s := NewStream(FormatClaudeAIREST, SSE, Deciders{
		ToolCall: changeEverything(&tools),
		Text:     func(p TextPiece) Answer { asked = append(asked, p); return Answer{} },
	})
	s.SetReply(replyMsgID)
	var out []byte
	for _, e := range evs {
		out = append(out, s.Feed(e.name, []byte(e.data), e.raw())...)
	}
	out = append(out, s.Flush()...)
	if !bytes.Equal(out, raws(evs)) {
		t.Fatal("the reply changed")
	}
	if len(asked) == 0 || asked[0].ID != replyMsgID+":0" {
		t.Fatalf("text ids %+v", asked)
	}
	if len(tools) != 1 || !tools[0].Advisory {
		t.Fatalf("tools %+v", tools)
	}
}
