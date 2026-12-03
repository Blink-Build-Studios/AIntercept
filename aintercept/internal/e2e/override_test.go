//go:build e2e

// End-to-end test of override mode (docs/OVERRIDE.md) through a real Envoy
// running the chart's own config with override on: scripts/test-interceptor.sh
// renders it with three aliases (claude.e2e.example.com -> api.anthropic.com,
// codex.e2e.example.com -> chatgpt.com, new.e2e.example.com ->
// new.example.test, the catch-all's), enforce on api.anthropic.com/v1/messages
// with the example redact Interceptor, and a TCP pass-through standing in for
// the ingress as its one trusted proxy (test/interceptor/compose.yml). The
// upstreams are the fixture, answering as those hosts over verified TLS; the
// identity lookups go to the fixture too (its fake keys' organizations).
package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/wsframe"
)

var (
	overrideAddr   = envOr("E2E_OVERRIDE", "localhost:18080")        // straight to the listener: an untrusted peer
	tunnelAddr     = envOr("E2E_OVERRIDE_TUNNEL", "localhost:18081") // through the trusted proxy
	overrideEvents = envOr("E2E_OVERRIDE_EVENTS", "../../../test/interceptor/out/events-override.ndjson")
)

const (
	claudeAlias = "claude.e2e.example.com"
	codexAlias  = "codex.e2e.example.com"
	newAlias    = "new.e2e.example.com"
	// The fixture's fake Anthropic API keys (fixture/cmd/fixture/override.go).
	keyAllowed  = "sk-ant-api03-E2E-ALLOWED-FAKE"
	keyForeign  = "sk-ant-api03-E2E-FOREIGN-FAKE"
	keySlow     = "sk-ant-api03-E2E-SLOW-FAKE"
	orgForeign  = "e2e-other-org"
	gateRefusal = "This endpoint accepts credentials of specific organizations."
)

// aliasDo sends a request to host (an alias) at addr, as a client whose base
// URL is http://<alias> would.
func aliasDo(t *testing.T, addr, method, host, path, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, "http://"+addr+path, r)
	req.Host = host
	req.Header.Set("User-Agent", "claude-cli/9.9.9 (external, cli)")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// upstreamSaw is the fixture's /headers answer: the request as it arrived.
type upstreamSaw struct {
	Host, Proto, Marker string
	Headers             map[string]string
}

func sawOf(t *testing.T, body string) upstreamSaw {
	t.Helper()
	var s upstreamSaw
	if err := json.Unmarshal([]byte(body), &s); err != nil || s.Marker != fixtureMarker {
		t.Fatalf("not the upstream's answer: %s", body)
	}
	return s
}

// overrideRecord waits for the override observer's complete row for a call
// whose path starts with path.
func overrideRecord(t *testing.T, path string) events.Event {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range readEventsFrom(overrideEvents) {
			if (e.Phase == events.PhaseComplete || e.Phase == events.PhaseWSConnection) && strings.HasPrefix(e.Path, path) {
				return e
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("the override observer has no record of %s", path)
	return events.Event{}
}

// overrideRecorded reports whether the override observer recorded any row for path.
func overrideRecorded(path string) bool {
	for _, e := range readEventsFrom(overrideEvents) {
		if strings.HasPrefix(e.Path, path) {
			return true
		}
	}
	return false
}

// An alias's call reaches its upstream with :authority rewritten to the
// upstream's, the ingress's headers and the gate's removed, over the
// upstream's own verified TLS; recorded as the upstream's call, with the
// alias. A client's copy of the gate's verdict means nothing.
func TestOverrideReachesTheUpstream(t *testing.T) {
	for _, c := range []struct{ alias, upstream string }{{claudeAlias, "api.anthropic.com"}, {newAlias, "new.example.test"}} {
		path := "/headers/" + tag(t)
		resp, body := aliasDo(t, overrideAddr, "GET", c.alias, path, "", map[string]string{
			"x-api-key": keyAllowed, "cf-ray": "e2e", "cf-connecting-ip": "203.0.113.9", "x-forwarded-for": "203.0.113.9",
			"x-real-ip": "203.0.113.9", "x-aintercept-org-check": "allowed", "x-aintercept-org": "e2e-org",
		})
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d: %s", c.alias, resp.StatusCode, body)
		}
		saw := sawOf(t, body)
		if saw.Host != c.upstream {
			t.Errorf("%s: the upstream saw Host %q, want %q", c.alias, saw.Host, c.upstream)
		}
		for h := range saw.Headers {
			if strings.HasPrefix(h, "cf-") || strings.HasPrefix(h, "x-forwarded-") || strings.HasPrefix(h, "x-aintercept-") ||
				strings.HasPrefix(h, "x-envoy-") || h == "x-real-ip" {
				t.Errorf("%s: the upstream received %s", c.alias, h)
			}
		}
		e := overrideRecord(t, path)
		if e.Host != c.upstream || e.Alias != c.alias || e.Status != 200 {
			t.Errorf("%s: record host %q alias %q status %d", c.alias, e.Host, e.Alias, e.Status)
		}
	}
}

// A Host that isn't an alias gets Envoy's 404: never forwarded, never
// recorded.
func TestOverrideUnknownHost(t *testing.T) {
	path := "/" + tag(t)
	resp, body := aliasDo(t, overrideAddr, "GET", "nope.e2e.example.com", path, "", nil)
	if resp.StatusCode != 404 || strings.Contains(body, fixtureMarker) {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	for _, host := range []string{"api.anthropic.com", "new.example.test"} { // nor an upstream's own name
		if resp, body := aliasDo(t, overrideAddr, "GET", host, path, "", nil); resp.StatusCode != 404 || strings.Contains(body, fixtureMarker) {
			t.Errorf("Host %s: status %d: %s", host, resp.StatusCode, body)
		}
	}
	time.Sleep(2 * time.Second)
	if overrideRecorded(path) {
		t.Error("a request to an unknown host was recorded")
	}
}

// SSE streams through an alias.
func TestOverrideSSE(t *testing.T) {
	resp, body := aliasDo(t, overrideAddr, "GET", newAlias, "/stream", "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") ||
		strings.Count(body, "event: chunk") != 5 || !strings.Contains(body, "event: done") {
		t.Fatalf("status %d, %s: %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
}

// gRPC (HTTP/2 cleartext to the listener, trailers) through an alias.
func TestOverrideGRPC(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///"+overrideAddr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithAuthority(newAlias))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("gRPC call: %v", err)
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Errorf("status %v", resp.GetStatus())
	}
	// Observed as the catch-all's gRPC is (its request's rows: the observing
	// filter skips trailers, which end a gRPC response).
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range readEventsFrom(overrideEvents) {
			if e.Phase == events.PhaseRequestHeaders && e.Path == "/grpc.health.v1.Health/Check" {
				if e.Host != "new.example.test" || e.Alias != newAlias {
					t.Errorf("record host %q alias %q", e.Host, e.Alias)
				}
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Error("the override observer has no record of the gRPC call")
}

// A WebSocket through an alias: the catch-all's upstream, and a dedicated
// one's (Codex's responses socket, chatgpt.com).
func TestOverrideWebSocket(t *testing.T) {
	for _, c := range []struct{ alias, path, upstream string }{
		{newAlias, "/ws", "new.example.test"},
		{codexAlias, "/backend-api/codex/responses", "chatgpt.com"},
	} {
		conn, err := net.Dial("tcp", overrideAddr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		var nonce [16]byte
		_, _ = rand.Read(nonce[:])
		_, _ = io.WriteString(conn, "GET "+c.path+" HTTP/1.1\r\nHost: "+c.alias+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "+base64.StdEncoding.EncodeToString(nonce[:])+"\r\n\r\n")
		r := bufio.NewReader(conn)
		if status, _ := r.ReadString('\n'); !strings.Contains(status, "101") {
			t.Fatalf("%s upgrade: %q", c.alias, status)
		}
		for {
			l, err := r.ReadString('\n')
			if err != nil || l == "\r\n" {
				break
			}
		}
		_, _ = conn.Write(wsframe.Encode(wsframe.OpText, []byte("hello"), true))
		if op, msg := wsRead(t, r); op != wsframe.OpText || msg != "echo: hello (silly clown)" {
			t.Errorf("%s reply %d %q", c.alias, op, msg)
		}
		_, _ = conn.Write(wsframe.Encode(wsframe.OpClose, nil, true))
		conn.Close()
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range readEventsFrom(overrideEvents) {
			if e.Phase == events.PhaseWSConnection && e.Host == "chatgpt.com" && e.Alias == codexAlias {
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Error("no WebSocket connection row for the codex alias")
}

// messagesTo posts a model call to the Claude alias with an Anthropic key.
func messagesTo(t *testing.T, key, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	h := map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01"}
	for k, v := range hdr {
		h[k] = v
	}
	return aliasDo(t, overrideAddr, "POST", claudeAlias, "/v1/messages", body, h)
}

// The org gate, from the provider's own answers: a key the lookup places in
// the allowed organization is allowed; one in another is refused before the
// call goes upstream, in Anthropic's own error shape, and recorded; a client
// naming the allowed org or forging the gate's verdict changes nothing.
func TestOverrideOrgGate(t *testing.T) {
	body := `{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"` + tag(t) + `"}]}`
	resp, rb := messagesTo(t, keyAllowed, body, nil)
	if resp.StatusCode != 200 || resp.Header.Get("X-Fixture-Received-Sha256") == "" {
		t.Fatalf("allowed key: status %d: %s", resp.StatusCode, rb)
	}
	for name, hdr := range map[string]map[string]string{
		"plain":          nil,
		"naming orgs":    {"anthropic-organization-id": "e2e-org", "x-organization-uuid": "e2e-org"},
		"forged verdict": {"x-aintercept-org-check": "allowed", "x-aintercept-org": "e2e-org"},
	} {
		resp, rb := messagesTo(t, keyForeign, body, hdr)
		var e struct {
			Type  string
			Error struct{ Type, Message string }
		}
		if resp.StatusCode != 403 || json.Unmarshal([]byte(rb), &e) != nil || e.Type != "error" ||
			e.Error.Type != "permission_error" || e.Error.Message != gateRefusal || resp.Header.Get("X-Fixture-Received-Sha256") != "" {
			t.Errorf("foreign key, %s: status %d: %s", name, resp.StatusCode, rb)
		}
	}
	// ChatGPT: naming a workspace outside the list.
	resp, rb = aliasDo(t, overrideAddr, "POST", codexAlias, "/backend-api/codex/responses", `{"model":"m"}`,
		map[string]string{"authorization": "Bearer e2e-codex", "chatgpt-account-id": "e2e-other-workspace"})
	if resp.StatusCode != 403 || !strings.Contains(rb, `"detail":`) {
		t.Errorf("foreign workspace: status %d: %s", resp.StatusCode, rb)
	}
	deadline := time.Now().Add(15 * time.Second)
	var checks map[string]bool
	for time.Now().Before(deadline) {
		checks = map[string]bool{}
		for _, e := range readEventsFrom(overrideEvents) {
			if e.Phase == events.PhaseComplete && e.Alias == claudeAlias && e.Path == "/v1/messages" {
				checks[e.OrgCheck+"/"+strconv.Itoa(e.Status)] = true
			}
		}
		if checks["allowed/200"] && checks["denied/403"] {
			// The refusal passes the call filters' response side too: only the
			// gate's record of it exists, no response-only row.
			for _, e := range readEventsFrom(overrideEvents) {
				if e.Phase == events.PhaseComplete && e.Host == "" {
					t.Errorf("a row with no request (the gate's refusal, recorded twice?): status %d, %s", e.Status, e.Error)
				}
			}
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Errorf("records %v; want an allowed 200 and a denied 403", checks)
}

// A credential whose organization isn't known is allowed (recorded unknown);
// the organization its response names gates its next call.
func TestOverrideLearnsFromTheResponse(t *testing.T) {
	key := "sk-ant-api03-E2E-UNKNOWN-" + strings.ToUpper(tag(t))
	body := `{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp, rb := messagesTo(t, key, body, map[string]string{"x-fixture-org": orgForeign})
	if resp.StatusCode != 200 {
		t.Fatalf("first call: status %d: %s", resp.StatusCode, rb)
	}
	if resp, rb := messagesTo(t, key, body, nil); resp.StatusCode != 403 || !strings.Contains(rb, gateRefusal) {
		t.Errorf("after its response named %s: status %d: %s", orgForeign, resp.StatusCode, rb)
	}
}

// A lookup slower than the gate's wait leaves the call unknown, and allowed;
// once it's answered, the next call is checked.
func TestOverrideLookupWait(t *testing.T) {
	path := "/headers/" + tag(t)
	get := func() {
		t.Helper()
		if resp, rb := aliasDo(t, overrideAddr, "GET", claudeAlias, path, "", map[string]string{"x-api-key": keySlow}); resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, rb)
		}
	}
	start := time.Now()
	get()
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("the call waited %s for a 1 s lookup; the gate waits 500 ms", d)
	}
	time.Sleep(1500 * time.Millisecond)
	get()
	deadline := time.Now().Add(15 * time.Second)
	var got []string
	for time.Now().Before(deadline) {
		got = nil
		for _, e := range readEventsFrom(overrideEvents) {
			if e.Phase == events.PhaseComplete && e.Path == path {
				got = append(got, e.OrgCheck)
			}
		}
		if len(got) >= 2 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if len(got) != 2 || got[0] != "unknown" || got[1] != "allowed" {
		t.Errorf("org checks %v; want the slow key's first call unknown, its next allowed", got)
	}
}

// Interceptor enforcement through an alias is the transparent listener's: the
// prompt is redacted before it goes upstream, the reply before the client
// sees it, and the forbidden model is answered with the Interceptor's
// refusal.
func TestOverrideEnforce(t *testing.T) {
	resp, body := messagesTo(t, keyAllowed, clowns, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := received(t, resp); !strings.Contains(got, `"content":"hello [redacted]"`) {
		t.Errorf("upstream received %q; want the prompt redacted", got)
	}
	if r := readReply(t, body); r.text != "what a [redacted]" {
		t.Errorf("reply %+v; want the phrase redacted", r)
	}
	forbidden := `{"model":"forbidden-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp, body = messagesTo(t, keyAllowed, forbidden, nil)
	if r := readReply(t, body); resp.StatusCode != 200 || r.text != "forbidden-model isn't approved for use here." {
		t.Errorf("forbidden model: status %d, reply %+v", resp.StatusCode, r)
	}
}

// Trusted proxies decide the client's IP: a forged cf-connecting-ip from an
// untrusted peer is ignored (the connection's address is recorded); the same
// header through the trusted proxy is used.
func TestOverrideClientIP(t *testing.T) {
	const claimed = "203.0.113.77"
	direct, tunneled := "/headers/"+tag(t)+"-direct", "/headers/"+tag(t)+"-tunnel"
	for _, c := range []struct{ addr, path string }{{overrideAddr, direct}, {tunnelAddr, tunneled}} {
		resp, body := aliasDo(t, c.addr, "GET", newAlias, c.path, "", map[string]string{"cf-connecting-ip": claimed})
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d: %s", c.addr, resp.StatusCode, body)
		}
		if saw := sawOf(t, body); saw.Headers["cf-connecting-ip"] != "" {
			t.Errorf("%s: the upstream received cf-connecting-ip", c.addr)
		}
	}
	if ip := overrideRecord(t, direct).IP; ip == claimed || ip == "" {
		t.Errorf("an untrusted peer's cf-connecting-ip was used: recorded %q", ip)
	}
	if ip := overrideRecord(t, tunneled).IP; ip != claimed {
		t.Errorf("through the trusted proxy: recorded %q, want %q", ip, claimed)
	}
}

// Fail open: with the observer stopped, an alias still serves (the gate's
// wait runs out, and the call passes, as observe mode does).
func TestZZOverrideFailsOpen(t *testing.T) {
	dc(t, "pause", "override-observer")
	defer dcTry("unpause", "override-observer")
	start := time.Now()
	resp, body := aliasDo(t, overrideAddr, "GET", claudeAlias, "/headers/"+tag(t), "", map[string]string{"x-api-key": keyForeign})
	if resp.StatusCode != 200 {
		t.Fatalf("with the observer down: status %d: %s", resp.StatusCode, body)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	dc(t, "unpause", "override-observer")
}

// rawAlias sends a raw HTTP/1.1 request to the Claude alias (repeated
// headers kept as sent) and returns the status line and the body.
func rawAlias(t *testing.T, path, headers string) (string, string) {
	t.Helper()
	conn, err := net.Dial("tcp", overrideAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	_, _ = io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: "+claudeAlias+"\r\n"+headers+"Connection: close\r\n\r\n")
	b, _ := io.ReadAll(conn)
	status, rest, _ := strings.Cut(string(b), "\r\n")
	_, body, _ := strings.Cut(rest, "\r\n\r\n")
	return status, body
}

// A request carrying more than one credential is refused before it goes
// upstream: a foreign x-api-key beside a garbage bearer (the provider
// authenticates with the x-api-key; the key hash would name the bearer), and
// a repeated x-api-key, in both orders (Envoy passes both; the provider may
// use either).
func TestOverrideMultipleCredentials(t *testing.T) {
	body := `{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"` + tag(t) + `"}]}`
	resp, rb := messagesTo(t, keyForeign, body, map[string]string{"authorization": "Bearer e2e-garbage"})
	if resp.StatusCode != 403 || resp.Header.Get("X-Fixture-Received-Sha256") != "" || !strings.Contains(rb, `"permission_error"`) {
		t.Errorf("foreign x-api-key and a bearer: status %d: %s", resp.StatusCode, rb)
	}
	for _, order := range [][2]string{{keyForeign, keyAllowed}, {keyAllowed, keyForeign}} {
		path := "/headers/" + tag(t)
		status, rb := rawAlias(t, path, "x-api-key: "+order[0]+"\r\nx-api-key: "+order[1]+"\r\n")
		if !strings.Contains(status, " 403 ") || strings.Contains(rb, fixtureMarker) {
			t.Errorf("x-api-key %s then %s: %s: %s", order[0], order[1], status, rb)
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		n := 0
		for _, e := range readEventsFrom(overrideEvents) {
			if e.Phase == events.PhaseComplete && e.Alias == claudeAlias && e.OrgCheck == "denied" && strings.Contains(e.Error, "multiple_credentials") {
				n++
			}
		}
		if n >= 3 {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Error("the refusals weren't recorded denied (multiple_credentials)")
}
