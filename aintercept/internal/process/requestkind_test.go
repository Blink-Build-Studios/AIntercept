package process

import "testing"

// RequestKind is the endpoint catalog's channel (events/endpoints.json), by
// host and method as well as path, and "unknown" for anything it doesn't name.
func TestRequestKind(t *testing.T) {
	cases := []struct {
		host, method, path, want string
	}{
		{"api.anthropic.com", "POST", "/v1/messages?beta=true", "model"},
		{"api.anthropic.com", "POST", "/v1/messages/count_tokens", "count"},
		{"api.anthropic.com", "POST", "/api/event_logging/v2/batch", "analytics"},
		{"api.anthropic.com", "GET", "/api/eval/sdk-x", "flags"},
		{"api.anthropic.com", "GET", "/api/oauth/profile", "account"},
		{"api.anthropic.com", "POST", "/v1/code/sessions/s/worker/events", "session_events"},
		{"chatgpt.com", "POST", "/backend-api/codex/responses", "model"},
		{"chatgpt.com", "GET", "/backend-api/wham/usage", "usage"},
		{"chatgpt.com", "GET", "/backend-api/plugins/list", "catalog"},
		{"ab.chatgpt.com", "POST", "/otlp/v1/metrics", "metrics"},
		{"api.openai.com", "POST", "/v1/responses", "model"},
		// Same path, another host: not the catalog's endpoint.
		{"new.example", "POST", "/v1/messages", "unknown"},
		{"api.anthropic.com", "GET", "/api/never_seen", "unknown"},
	}
	for _, c := range cases {
		if got := RequestKind(c.host, c.method, c.path); got != c.want {
			t.Errorf("RequestKind(%s %s %s) = %q, want %q", c.method, c.host, c.path, got, c.want)
		}
	}
}
