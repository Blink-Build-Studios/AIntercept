package canon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// Atomic cases for the canonical mapping: each input in each situation it
// arrives in, and exactly what it becomes.

func TestIsModelCall(t *testing.T) {
	cc := func(path string) *Request {
		return &Request{Product: ProductClaudeCode, SessionID: "s", Host: "api.anthropic.com", Path: path}
	}
	cases := []struct {
		name string
		r    *Request
		want bool
	}{
		{"claude code messages", cc("/v1/messages?beta=true"), true},
		{"count_tokens isn't one", cc("/v1/messages/count_tokens"), false},
		{"another path", cc("/api/oauth/profile"), false},
		{"synthetic", &Request{Synthetic: true, Product: ProductClaudeCode, SessionID: "s", Host: "api.anthropic.com", Path: "/v1/messages"}, false},
		{"no session", &Request{Product: ProductClaudeCode, Host: "api.anthropic.com", Path: "/v1/messages"}, false},
		{"codex websocket turn", &Request{Product: ProductCodex, SessionID: "t", Host: "chatgpt.com", Path: "/backend-api/codex/responses", WSTurn: 1}, true},
		{"codex http POST", &Request{Product: ProductCodex, SessionID: "t", Host: "chatgpt.com", Path: "/backend-api/codex/responses", Method: "POST"}, true},
		{"codex GET (the upgrade)", &Request{Product: ProductCodex, SessionID: "t", Host: "chatgpt.com", Path: "/backend-api/codex/responses", Method: "GET"}, false},
		{"another product", &Request{Product: "web", SessionID: "x", Host: "claude.ai"}, false},
	}
	for _, c := range cases {
		if got := IsModelCall(c.r); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// IsInference counts every model call to a provider, whatever the client and
// with or without a session (handoff §11U): the endpoint catalog's model
// channel (events/endpoints.json), one case per entry, and the exclusions the
// catalog can't express (a probe, count_tokens, a Codex prewarm, a read).
func TestIsInference(t *testing.T) {
	call := func(method, host, path string) *Request { return &Request{Method: method, Host: host, Path: path} }
	codexTurn := &Request{Method: "GET", Host: "chatgpt.com", Path: "/backend-api/codex/responses", WSTurn: 2, Transport: "websocket"}
	cases := []struct {
		name string
		r    *Request
		want bool
	}{
		// anthropic/claude-code/model-stream, anthropic/curl/error-401.
		{"Claude Code messages", call("POST", "api.anthropic.com", "/v1/messages?beta=true"), true},
		{"curl messages, no session", call("POST", "api.anthropic.com", "/v1/messages"), true},
		{"messages on the default port", call("POST", "api.anthropic.com:443", "/v1/messages"), true},
		// anthropic/claude-code/count-tokens.
		{"count_tokens isn't one", call("POST", "api.anthropic.com", "/v1/messages/count_tokens?beta=true"), false},
		{"count_tokens, any method, isn't one", call("GET", "api.anthropic.com", "/v1/messages/count_tokens"), false},
		{"a batch's results (GET) aren't one", call("GET", "api.anthropic.com", "/v1/messages/batches/b1/results"), false},
		{"the profile isn't one", call("GET", "api.anthropic.com", "/api/oauth/profile"), false},
		{"analytics isn't one", call("POST", "api.anthropic.com", "/api/event_logging/v2/batch"), false},
		// claude.ai's chat turn (events/webchat.go applyWebChat; the desktop app wraps it).
		{"claude.ai completion", call("POST", "claude.ai", "/api/organizations/org-1/chat_conversations/conv-1/completion"), true},
		{"claude.ai retry", call("POST", "claude.ai", "/api/organizations/org-1/chat_conversations/conv-1/retry_completion"), true},
		{"claude.ai account isn't one", call("GET", "claude.ai", "/api/account"), false},
		{"claude.ai upload isn't one", call("POST", "claude.ai", "/api/organizations/org-1/conversations/conv-1/wiggle/upload-file"), false},
		// openai/codex/model-ws, model-http; openai/curl/codex-error-401.
		{"Codex WebSocket turn", codexTurn, true},
		{"Codex HTTP turn", call("POST", "chatgpt.com", "/backend-api/codex/responses"), true},
		{"Codex WebSocket upgrade isn't one", call("GET", "chatgpt.com", "/backend-api/codex/responses"), false},
		{"Codex prewarm isn't one (nothing generated)", &Request{Method: "GET", Host: "chatgpt.com", Path: "/backend-api/codex/responses", WSTurn: 1, HiddenKind: "prewarm"}, false},
		{"Codex web search isn't one", call("POST", "chatgpt.com", "/backend-api/codex/alpha/search"), false},
		// ChatGPT web's turn (events/webchat.go applyWebChat).
		{"ChatGPT web turn", call("POST", "chatgpt.com", "/backend-api/f/conversation"), true},
		{"ChatGPT web turn, older path", call("POST", "chatgpt.com", "/backend-api/conversation"), true},
		{"ChatGPT files isn't one", call("POST", "chatgpt.com", "/backend-api/files"), false},
		// openai/curl/responses-error-401, chat-error-401.
		{"OpenAI responses", call("POST", "api.openai.com", "/v1/responses"), true},
		{"OpenAI chat completions", call("POST", "api.openai.com", "/v1/chat/completions"), true},
		{"OpenAI me isn't one", call("GET", "api.openai.com", "/v1/me"), false},
		{"a stored OpenAI response (GET) isn't one", call("GET", "api.openai.com", "/v1/responses/resp_1"), false},
		// The endpoint catalog's gemini.generate.
		{"Gemini generateContent", call("POST", "generativelanguage.googleapis.com", "/v1beta/models/gemini-2.5-pro:generateContent"), true},
		{"Gemini models list isn't one", call("GET", "generativelanguage.googleapis.com", "/v1beta/models"), false},
		{"the same path on another host isn't one", call("POST", "example.com", "/v1/messages"), false},
		{"synthetic", &Request{Synthetic: true, Method: "POST", Host: "api.anthropic.com", Path: "/v1/messages"}, false},
	}
	for _, c := range cases {
		if got := IsInference(c.r); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestApplyCodex(t *testing.T) {
	cases := []struct {
		name string
		e    events.Event
		want Request
	}{
		{"no metadata: nothing", events.Event{}, Request{}},
		{"thread and turn", events.Event{ClientMetadata: map[string]any{"thread_id": "t1", "session_id": "s1", "turn_id": "u1", "installation_id": "i1"}},
			Request{SessionID: "t1", PromptID: "u1", DeviceID: "i1"}},
		{"session when no thread", events.Event{ClientMetadata: map[string]any{"session_id": "s1"}}, Request{SessionID: "s1"}},
		{"prewarm (flag)", events.Event{Prewarm: true, ClientMetadata: map[string]any{"thread_id": "t1", "turn_id": "u1"}},
			Request{SessionID: "t1", HiddenKind: "prewarm"}},
		{"prewarm (request kind)", events.Event{ClientMetadata: map[string]any{"thread_id": "t1", "turn_id": "u1", "request_kind": "prewarm"}},
			Request{SessionID: "t1", HiddenKind: "prewarm", ExtJSON: `{"request_kind":"prewarm"}`}},
		{"title", events.Event{ClientMetadata: map[string]any{"thread_id": "t1", "turn_id": "u1", "thread_source": "thread_title"}},
			Request{SessionID: "t1", HiddenKind: "title", ExtJSON: `{"thread_source":"thread_title"}`}},
		{"ext keeps the known keys, set ones only", events.Event{ClientMetadata: map[string]any{"thread_id": "t1", "sandbox": "x",
			"agent_name": "", "parent_thread_id": nil, "unknown_key": "y"}}, Request{SessionID: "t1", ExtJSON: `{"sandbox":"x"}`}},
	}
	for _, c := range cases {
		var r Request
		ApplyCodex(&r, &c.e)
		if r != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, r, c.want)
		}
	}
}

func TestEventFrom(t *testing.T) {
	row := func(ce events.ClientEvent) (*events.Event, []byte) {
		e := &events.Event{CorrelationID: "a1", TimestampNS: 100, Seq: 4, ClientEvent: &ce, AccountUUID: "row-acct"}
		b, _ := json.Marshal(e)
		return e, b
	}
	e, l := row(events.ClientEvent{Source: "claude_code", Name: "n", ID: "e1", Timestamp: "2026-11-12T10:00:00Z",
		Data: map[string]any{"additional_metadata": map[string]any{"b": 1.0, "a": "x", "cc_prompt_id": "p", "prompt_index": "3",
			"requestId": "r", "toolUseID": "tu", "permissionMode": "default"}, "env": map[string]any{"platform": "darwin"}, "head_sha": "abc"}})
	ev := EventFrom(e, l, "f")
	if ev.EventKey != "a1/e1" || ev.NS == ev.RowNS || ev.PromptID != "p" || ev.PromptIndex != 3 || ev.RequestID != "r" ||
		ev.ToolUseID != "tu" || ev.PermissionMode != "default" || ev.HeadSHA != "abc" || ev.SourceFile != "f" ||
		!strings.Contains(ev.MetadataJSON, `"cc_prompt_id"`) || ev.EnvJSON != `{"platform":"darwin"}` || ev.PersonID != "" {
		t.Fatalf("claude code event: %+v", ev)
	}

	e, l = row(events.ClientEvent{Source: "claude_code", Name: "n", Timestamp: "not a time", Data: map[string]any{"additional_metadata": nil}})
	ev = EventFrom(e, l, "f")
	if !strings.HasPrefix(ev.EventKey, "a1/h") || ev.NS != 100 || ev.MetadataJSON != "" || ev.EnvJSON != "" {
		t.Fatalf("unnumbered, no clock, null metadata: %+v", ev)
	}

	e, l = row(events.ClientEvent{Source: "codex", Name: "codex_turn_event", ID: "c1",
		Data: map[string]any{"turn_id": "u1", "status": "completed", "tool_use_id": "tu2"}})
	ev = EventFrom(e, l, "f")
	if ev.PromptID != "u1" || ev.MetadataJSON != `{"status":"completed","tool_use_id":"tu2","turn_id":"u1"}` || ev.PersonID != "row-acct" {
		t.Fatalf("codex event: %+v", ev)
	}
}

func TestRequestFromKeepsToolUsesAndMergesProvider(t *testing.T) {
	e := &events.Event{CorrelationID: "c", Phase: events.PhaseComplete, ToolUses: []events.ToolCallCount{{Name: "Bash", Count: 2}},
		Provider: map[string]string{"b": "complete"}}
	r := RequestFrom(e, &Pending{CorrelationID: "c", ProviderJSON: `{"a":"headers","b":"headers"}`}, "f")
	if r.ToolUsesJSON == "" || r.ProviderJSON != `{"a":"headers","b":"complete"}` {
		t.Fatalf("tool uses %q provider %q", r.ToolUsesJSON, r.ProviderJSON)
	}
}

// The request's tool list (handoff §11S, "offered vs used"): its names, sorted and distinct, so two
// requests offering the same tools in another order carry the same list.
func TestRequestFromKeepsTheToolList(t *testing.T) {
	e := &events.Event{CorrelationID: "c", Phase: events.PhaseComplete, ToolsAvailable: []events.ToolRef{
		{Name: "Read", Tool: "Read", Kind: "builtin"}, {Name: "mcp__linear__list_issues", Server: "linear", Tool: "list_issues", Kind: "mcp"},
		{Name: "Bash", Tool: "Bash", Kind: "builtin"}, {Name: "Read", Tool: "Read", Kind: "builtin"}}}
	if r := RequestFrom(e, nil, "f"); r.ToolsOffered != `["Bash","Read","mcp__linear__list_issues"]` {
		t.Fatalf("tools offered %q", r.ToolsOffered)
	}
	if r := RequestFrom(&events.Event{CorrelationID: "c"}, nil, "f"); r.ToolsOffered != "" {
		t.Fatalf("no tool list: %q", r.ToolsOffered)
	}
}

func TestValueConversions(t *testing.T) {
	for v, want := range map[any]string{"s": "s", true: "true", 1.5: "1.5", 3: ""} {
		if got := str(v); got != want {
			t.Errorf("str(%v) = %q", v, got)
		}
	}
	for v, want := range map[any]int64{2.9: 2, "7": 7, "x": 0, true: 0} {
		if got := num(v); got != want {
			t.Errorf("num(%v) = %d", v, got)
		}
	}
	if Marshal(map[string]string{}) != "" || Marshal(make(chan int)) != "" || Marshal([]int{1}) != "[1]" {
		t.Fatal("Marshal: empty map and unencodable values are empty")
	}
}

// Claude Code's user agent names its entrypoint second; an SDK or app that
// embeds it follows (a capture from the Claude desktop app, in the corpus).
func TestClientOfClaudeCode(t *testing.T) {
	for ua, want := range map[string]string{
		"claude-cli/2.1.3 (external, cli)":                                 "cli",
		"claude-cli/2.1.326 (external, claude-desktop, agent-sdk/0.3.326)": "claude-desktop",
		"claude-cli/2.1.326 (external, sdk-ts)":                            "sdk-ts",
		"claude-code/2.1.321":                                              "",
	} {
		r := Request{UserAgent: ua, Product: ProductClaudeCode}
		if got, _ := ClientOf(&r, ""); got != want {
			t.Errorf("%s: client %q, want %q", ua, got, want)
		}
	}
}
