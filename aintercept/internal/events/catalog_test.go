package events

import (
	"encoding/json"
	"strings"
	"testing"
)

// withCatalog swaps in a test catalog for the duration of a test.
func withCatalog(t *testing.T, js string) {
	t.Helper()
	c, err := loadCatalog([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	old := catalog
	catalog = c
	t.Cleanup(func() { catalog = old })
}

// The shipped catalog loads and every entry is well formed.
func TestCatalog_Valid(t *testing.T) {
	c, err := loadCatalog(endpointsJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range c.validate() {
		t.Error(e)
	}
	if len(c.Endpoints) == 0 {
		t.Fatal("empty catalog")
	}
}

func TestCatalog_ValidateRejects(t *testing.T) {
	cases := map[string]string{
		"duplicate id":     `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"parsed"},{"id":"a","hosts":["h"],"path":"/q","channel":"x","status":"parsed"}]}`,
		"missing id":       `{"channels":{"x":""},"endpoints":[{"hosts":["h"],"path":"/p","channel":"x","status":"parsed"}]}`,
		"no hosts":         `{"channels":{"x":""},"endpoints":[{"id":"a","path":"/p","channel":"x","status":"parsed"}]}`,
		"unrooted path":    `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"p","channel":"x","status":"parsed"}]}`,
		"uppercase host":   `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["H"],"path":"/p","channel":"x","status":"parsed"}]}`,
		"lowercase method": `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"methods":["get"],"path":"/p","channel":"x","status":"parsed"}]}`,
		"** not last":      `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/**/p","channel":"x","status":"parsed"}]}`,
		"unknown channel":  `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"y","status":"parsed"}]}`,
		"bad status":       `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"quiet"}]}`,
		"backlog no note":  `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"backlog"}]}`,
		"ignored no why":   `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"ignored","shapes":["s"]}]}`,
	}
	for name, js := range cases {
		c, err := loadCatalog([]byte(js))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(c.validate()) == 0 {
			t.Errorf("%s: want a validation error", name)
		}
	}
	if _, err := loadCatalog([]byte(`{`)); err == nil {
		t.Error("malformed JSON must fail to load")
	}
}

func TestMatchSegs(t *testing.T) {
	split := func(p string) []string { return strings.Split(strings.Trim(p, "/"), "/") }
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"/api/account", "/api/account", true},
		{"/api/account", "/api/account/", true},
		{"/api/account", "/api/accounts", false},
		{"/api/account", "/api/account/x", false},
		{"/api/organizations/*", "/api/organizations/o1", true},
		{"/api/organizations/*", "/api/organizations", false},
		{"/api/organizations/*", "/api/organizations//", false},
		{"/api/organizations/*/usage", "/api/organizations/o1/usage", true},
		{"/api/organizations/*/usage", "/api/organizations/o1/o2/usage", false},
		{"/v1/code/**", "/v1/code", true},
		{"/v1/code/**", "/v1/code/sessions/s1/worker/heartbeat", true},
		{"/v1/code/**", "/v1/codex", false},
		{"/*/models/*", "/v1beta/models/gemini:generateContent", true},
	}
	for _, c := range cases {
		if got := matchSegs(split(c.pattern), split(c.path)); got != c.want {
			t.Errorf("matchSegs(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestLookupEndpoint(t *testing.T) {
	withCatalog(t, `{"channels":{"a":"","b":"","c":""},"endpoints":[
		{"id":"specific","hosts":["h.example"],"methods":["POST"],"path":"/v1/x/special","channel":"a","status":"parsed"},
		{"id":"general","hosts":["h.example"],"path":"/v1/x/**","channel":"b","status":"backlog","note":"n"},
		{"id":"any-host","hosts":["*"],"path":"/otlp/**","channel":"c","status":"parsed"}]}`)
	cases := []struct {
		host, method, path, want string
	}{
		{"h.example", "POST", "/v1/x/special", "specific"},
		{"h.example", "GET", "/v1/x/special", "general"}, // method restricted: falls through
		{"h.example", "post", "/v1/x/special?q=1#f", "specific"},
		{"H.Example", "POST", "/v1/x/special", "specific"},
		{"h.example", "GET", "/v1/x", "general"},
		{"other.example", "GET", "/v1/x/y", ""},
		{"any.example", "POST", "/otlp/v1/metrics", "any-host"},
	}
	for _, c := range cases {
		got := ""
		if e := LookupEndpoint(c.host, c.method, c.path); e != nil {
			got = e.ID
		}
		if got != c.want {
			t.Errorf("LookupEndpoint(%s %s %s) = %q, want %q", c.method, c.host, c.path, got, c.want)
		}
	}
}

// The shipped catalog's channels, including the ones the path-only rule got
// wrong (OpenAI model calls, Codex search) and the unknown fallback.
func TestRequestChannel(t *testing.T) {
	cases := []struct {
		host, method, path, want string
	}{
		{"api.anthropic.com", "POST", "/v1/messages?beta=true", "model"},
		{"api.anthropic.com", "POST", "/v1/messages/count_tokens", "count"},
		{"api.anthropic.com", "POST", "/api/event_logging/v2/batch", "analytics"},
		{"api.anthropic.com", "GET", "/api/eval/sdk-x", "flags"},
		{"api.anthropic.com", "GET", "/api/oauth/profile", "account"},
		{"api.anthropic.com", "GET", "/api/oauth/usage", "usage"},
		{"api.anthropic.com", "GET", "/api/oauth/organizations/o1/plugins/list-plugins", "catalog"},
		{"api.anthropic.com", "POST", "/v1/code/sessions/cse_1/worker/events", "session_events"},
		{"api.anthropic.com", "GET", "/v1/code/sessions/cse_1/worker/events/stream", "session_events"},
		{"api.anthropic.com", "PUT", "/v1/code/sessions/cse_1/worker", "session"},
		{"api.anthropic.com", "POST", "/v1/code/sessions/cse_1/bridge", "auth"},
		{"api.anthropic.com", "POST", "/v1/code/sessions", "session"},
		{"api.anthropic.com", "POST", "/api/claude_code/metrics", "metrics"},
		{"api.anthropic.com", "GET", "/api/claude_code/settings", "config"},
		{"api.anthropic.com", "POST", "/api/frame/deploy/direct", "content"},
		{"api.anthropic.com", "POST", "/api/web/url_hash_check/browser_extension", "browser"},
		{"api.anthropic.com", "GET", "/v1/organizations/analytics/cost", "admin"},
		{"api.anthropic.com", "GET", "/api/desktop/darwin/arm64/squirrel/update", "infra"},
		{"claude.ai", "POST", "/api/organizations/o1/chat_conversations/c1/completion", "model"},
		{"claude.ai", "GET", "/api/organizations/o1/chat_conversations/c1", "session"},
		{"claude.ai", "GET", "/cdn-cgi/trace", "infra"},
		{"chatgpt.com", "POST", "/backend-api/codex/responses", "model"},
		{"chatgpt.com", "POST", "/backend-api/codex/alpha/search", "search"},
		{"chatgpt.com", "GET", "/backend-api/wham/usage", "usage"},
		{"ab.chatgpt.com", "POST", "/otlp/v1/metrics", "metrics"},
		{"api.openai.com", "POST", "/v1/responses", "model"},
		{"api.openai.com", "POST", "/v1/chat/completions", "model"},
		{"generativelanguage.googleapis.com", "POST", "/v1beta/models/gemini-x:generateContent", "model"},
		{"api.anthropic.com", "GET", "/api/something_new", ChannelUnknown},
		{"new.example", "POST", "/v1/messages", ChannelUnknown},
	}
	for _, c := range cases {
		if got := RequestChannel(c.host, c.method, c.path); got != c.want {
			t.Errorf("RequestChannel(%s %s %s) = %q, want %q", c.method, c.host, c.path, got, c.want)
		}
	}
	if _, ok := Channels()[ChannelUnknown]; !ok {
		t.Error("Channels must name unknown")
	}
}

func shapeOf(t *testing.T, req, resp string) string {
	t.Helper()
	fp := &SchemaFingerprint{}
	if req != "" {
		fp.Request = shapeBody([]byte(req), "")
	}
	if resp != "" {
		fp.Response = shapeBody([]byte(resp), "")
	}
	return ShapeOf(fp)
}

func TestShapeOf(t *testing.T) {
	base := shapeOf(t, `{"a":1,"b":{"c":"x"},"d":[{"e":1}]}`, `{"ok":true}`)
	if base == "" || len(base) != 16 {
		t.Fatalf("want a 16-hex shape, got %q", base)
	}
	same := []struct{ name, req, resp string }{
		{"values differ", `{"a":2,"b":{"c":"yyyyyyyy"},"d":[{"e":3},{"e":4}]}`, `{"ok":false}`},
		{"key order differs", `{"d":[{"e":1}],"b":{"c":"x"},"a":1}`, `{"ok":true}`},
		{"types differ", `{"a":"1","b":{"c":2},"d":[{"e":true}]}`, `{"ok":"yes"}`},
	}
	for _, c := range same {
		if got := shapeOf(t, c.req, c.resp); got != base {
			t.Errorf("%s: shape changed (%s vs %s)", c.name, got, base)
		}
	}
	differ := []struct{ name, req, resp string }{
		{"key added", `{"a":1,"b":{"c":"x"},"d":[{"e":1}],"f":1}`, `{"ok":true}`},
		{"nested key renamed", `{"a":1,"b":{"z":"x"},"d":[{"e":1}]}`, `{"ok":true}`},
		{"array element key", `{"a":1,"b":{"c":"x"},"d":[{"e":1},{"g":1}]}`, `{"ok":true}`},
		{"response key", `{"a":1,"b":{"c":"x"},"d":[{"e":1}]}`, `{"ok":true,"more":1}`},
		{"response kind", `{"a":1,"b":{"c":"x"},"d":[{"e":1}]}`, `not json`},
		{"no response", `{"a":1,"b":{"c":"x"},"d":[{"e":1}]}`, ``},
		{"key moved between halves", `{"a":1,"b":{"c":"x"},"d":[{"e":1}],"ok":true}`, `{}`},
	}
	for _, c := range differ {
		if got := shapeOf(t, c.req, c.resp); got == base {
			t.Errorf("%s: shape must change", c.name)
		}
	}
	if shapeOf(t, `{"a":[]}`, "") == shapeOf(t, `{"a":{}}`, "") {
		t.Error("an empty array and an empty object are different shapes")
	}
	if ShapeOf(nil) != "" || ShapeOf(&SchemaFingerprint{}) != "" {
		t.Error("no body: no shape")
	}
}

func TestClassifySample(t *testing.T) {
	reviewed := shapeOf(t, "", `{"version":"x"}`)
	withCatalog(t, `{"channels":{"m":"","i":"","x":""},"endpoints":[
		{"id":"p","hosts":["h"],"path":"/parsed","channel":"m","status":"parsed"},
		{"id":"b","hosts":["h"],"path":"/backlog","channel":"x","status":"backlog","note":"n"},
		{"id":"i","hosts":["h"],"path":"/ignored","channel":"i","status":"ignored","reason":"r","shapes":["`+reviewed+`"]}]}`)
	fp := func(reason, resp string) *SchemaFingerprint {
		f := &SchemaFingerprint{Reason: reason}
		if resp != "" {
			f.Response = shapeBody([]byte(resp), "")
		}
		return f
	}
	cases := []struct {
		name, path string
		fp         *SchemaFingerprint
		status, id string
		keep       bool
	}{
		{"not catalogued", "/new", fp("no_model,no_usage", `{}`), SampleUnrecognized, "", true},
		{"parsed with a gap", "/parsed", fp("no_usage", `{}`), SampleUnrecognized, "p", true},
		{"backlog", "/backlog", fp("no_model,no_usage", `{}`), SampleBacklog, "b", true},
		{"ignored, reviewed shape", "/ignored", fp("no_model,no_usage", `{"version":"y"}`), "", "i", false},
		{"ignored, new shape", "/ignored", fp("no_model,no_usage", `{"version":"y","new":1}`), SampleIgnoredShapeChanged, "i", true},
		{"client event", "/backlog#x", fp("new_client_event", ``), SampleClientEvent, "", true},
	}
	for _, c := range cases {
		status, e, keep := ClassifySample("h", "GET", c.path, c.fp)
		id := ""
		if e != nil {
			id = e.ID
		}
		if status != c.status || id != c.id || keep != c.keep {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q, %v)", c.name, status, id, keep, c.status, c.id, c.keep)
		}
	}
}

// The shipped ignored entries list only real shapes (16 hex characters).
func TestCatalog_IgnoredShapesWellFormed(t *testing.T) {
	var c catalogFile
	if err := json.Unmarshal(endpointsJSON, &c); err != nil {
		t.Fatal(err)
	}
	for _, e := range c.Endpoints {
		if e.Status != StatusIgnored {
			continue
		}
		if len(e.Shapes) == 0 {
			t.Errorf("%s: an ignored entry lists the shapes reviewed", e.ID)
		}
		for _, s := range e.Shapes {
			if len(s) != 16 || strings.Trim(s, "0123456789abcdef") != "" {
				t.Errorf("%s: %q is not a shape", e.ID, s)
			}
		}
	}
}

// Counted is the shipped catalog's counted endpoints, by host, method and path.
func TestCounted(t *testing.T) {
	cases := []struct {
		host, method, path string
		want               bool
	}{
		{"chatgpt.com", "GET", "/backend-api/ps/plugins/list?scope=GLOBAL&limit=200", true},
		{"chatgpt.com", "GET", "/backend-api/ps/plugins/list?scope=GLOBAL&limit=200&pageToken=x", true},
		{"ChatGPT.com", "get", "/backend-api/ps/plugins/list", true},
		{"chatgpt.com", "POST", "/backend-api/ps/plugins/list", false}, // method restricted
		{"chatgpt.com", "GET", "/backend-api/ps/plugins/installed", false},
		{"chatgpt.com", "POST", "/backend-api/ps/mcp", false},
		{"api.openai.com", "GET", "/backend-api/ps/plugins/list", false},
		{"api.anthropic.com", "POST", "/v1/messages", false},
	}
	for _, c := range cases {
		if got := Counted(c.host, c.method, c.path); got != c.want {
			t.Errorf("Counted(%s %s %s) = %v, want %v", c.method, c.host, c.path, got, c.want)
		}
	}
	if got := RequestChannel("chatgpt.com", "GET", "/backend-api/ps/plugins/list"); got != "catalog" {
		t.Errorf("the plugin directory's channel: %q", got)
	}
	if got := RequestChannel("chatgpt.com", "POST", "/backend-api/ps/mcp"); got != "catalog" {
		t.Errorf("the hosted MCP entry still matches after the directory's: %q", got)
	}
}

// A counted entry says why; a counted endpoint's samples are never reported.
func TestCatalog_Counted(t *testing.T) {
	c, err := loadCatalog([]byte(`{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"counted"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.validate()) == 0 {
		t.Error("a counted entry without a reason must fail validation")
	}
	withCatalog(t, `{"channels":{"x":""},"endpoints":[{"id":"a","hosts":["h"],"path":"/p","channel":"x","status":"counted","reason":"r"}]}`)
	if s, e, keep := ClassifySample("h", "GET", "/p", &SchemaFingerprint{Reason: "no_model,no_usage"}); keep || e == nil || e.ID != "a" || s != "" {
		t.Errorf("a counted endpoint's sample: got (%q, %v, %v), want dropped", s, e, keep)
	}
}
