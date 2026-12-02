//go:build e2e

// claude.ai end to end (docs/INTERCEPTOR.md, "claude.ai"): the fixture's
// fake claude.ai through Envoy, in the real wire layout (Connect-RPC,
// binary protobuf). The suite's Interceptor (observer-v2) answers the
// rabbit's phrase with tricks (Respond, rewritten), "swordfish" in reply
// text with [password], a tool call saying the rabbit's phrase with a
// Replace (advisory: recorded, not applied), and "e2e: refuse this" with an
// Error; the main observer's redact replaces "silly clown" both ways.
package e2e

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/convo"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

const (
	caiService  = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/"
	caiUser     = "11111111-1111-4111-8111-111111111111"
	caiReply    = "22222222-2222-4222-8222-222222222222"
	caiCorpus   = "../events/testdata/captures/anthropic/claude-desktop/"
	caiRabbit   = "I'm a sil" + "ly rab" + "bit"
	caiClown    = "sil" + "ly clown"
	caiSword    = "sword" + "fish"
	caiTricks   = "Well, tricks are for kids."
	caiPassword = "[password]"
)

func pbm(kv ...any) []byte {
	var out []byte
	for i := 0; i < len(kv); i += 2 {
		num := kv[i].(int)
		switch v := kv[i+1].(type) {
		case int:
			out = binary.AppendUvarint(binary.AppendUvarint(out, uint64(num)<<3), uint64(v))
		case string:
			out = binary.AppendUvarint(binary.AppendUvarint(out, uint64(num)<<3|2), uint64(len(v)))
			out = append(out, v...)
		case []byte:
			out = binary.AppendUvarint(binary.AppendUvarint(out, uint64(num)<<3|2), uint64(len(v)))
			out = append(out, v...)
		}
	}
	return out
}

// caiSend is a PerformAction send; signed adds a device signature (agent mode).
func caiSend(prompt string, signed bool) []byte {
	send := []any{1, caiUser, 2, caiReply, 3, prompt, 57, pbm(2, "claude-opus-5-5")}
	if signed {
		send = append(send, 35, pbm(1, "55555555-5555-4555-8555-555555555555", 2, pbm(1, "k", 2, "sig")))
	}
	return pbm(1, pbm(2, "conv-e2e"), 2, pbm(send...))
}

// caiCall posts a Connect-RPC call through Envoy: to the main observer
// (redact) or observer-v2 (the suite's).
func caiCall(t *testing.T, method string, body []byte, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", "http://"+envoyAddr+caiService+method, bytes.NewReader(body))
	req.Host = "claude.ai"
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Connect-Protocol-Version", "1")
	if method == "StreamTimeline" {
		req.Header.Set("Content-Type", "application/connect+proto")
		req.Header.Set("Connect-Accept-Encoding", "gzip")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", method, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b
}

// sentPrompt is the prompt of the send the fixture received.
func sentPrompt(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Fixture-Received"))
	if err != nil {
		t.Fatalf("X-Fixture-Received: %v", err)
	}
	r, ok := convo.Parse("claude.ai", caiService+"PerformAction", b)
	if !ok || len(r.Messages) == 0 {
		t.Fatalf("the fixture got no send: %x", b)
	}
	return r.Messages[0].Parts[0].Text
}

// field is a message's first length-delimited field num.
func field(b []byte, num int) ([]byte, bool) {
	for i := 0; i < len(b); {
		tag, n := binary.Uvarint(b[i:])
		if n <= 0 {
			return nil, false
		}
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

// envelopes splits a Connect stream; compressed ones are decompressed.
func envelopes(t *testing.T, b []byte) (flags []byte, msgs [][]byte) {
	t.Helper()
	for i := 0; i < len(b); {
		if i+5 > len(b) {
			t.Fatalf("a cut envelope at %d of %d", i, len(b))
		}
		n := int(binary.BigEndian.Uint32(b[i+1:]))
		m := b[i+5 : i+5+n]
		if b[i]&1 != 0 {
			zr, err := gzip.NewReader(bytes.NewReader(m))
			if err != nil {
				t.Fatal(err)
			}
			m, _ = io.ReadAll(zr)
		}
		flags, msgs = append(flags, b[i]), append(msgs, m)
		i += 5 + n
	}
	return flags, msgs
}

// blockText is a text block's text as the client sees it: deltas append,
// a full copy sets it.
func blockText(t *testing.T, b []byte, blk string) string {
	views := blockViews(t, b, blk)
	if len(views) == 0 {
		return ""
	}
	return views[len(views)-1]
}

// blockViews is the block's text as the client sees it after each envelope.
func blockViews(t *testing.T, b []byte, blk string) []string {
	t.Helper()
	text := ""
	var views []string
	flags, msgs := envelopes(t, b)
	for k, m := range msgs {
		if flags[k]&2 != 0 {
			continue
		}
		upd, _ := field(m, 1)
		if d, ok := field(upd, 2); ok {
			if id, _ := field(d, 1); string(id) == blk {
				if s, ok := field(d, 2); ok {
					text += string(s)
				}
			}
		}
		if e, ok := field(upd, 1); ok {
			if bl, ok := field(e, 5); ok {
				if id, _ := field(bl, 1); string(id) == blk {
					if s, ok := field(bl, 9); ok {
						text = string(s)
					}
				}
			}
		}
		views = append(views, text)
	}
	return views
}

var timelineRequest = convo.ConnectFrame("", pbm(1, "conv-e2e"))

// The send's prompt is replaced in place (redact, main observer).
func TestClaudeAISendReplaced(t *testing.T) {
	resp, _ := caiCall(t, "PerformAction", caiSend("hello "+caiClown, false), map[string]string{"x-e2e-observer": "main"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := sentPrompt(t, resp); got != "hello [redacted]" {
		t.Fatalf("the fixture got %q", got)
	}
}

// A device-signed send goes as sent: the Replace is recorded, not applied,
// with reason signed.
func TestClaudeAISignedSendNotApplied(t *testing.T) {
	resp, _ := caiCall(t, "PerformAction", caiSend("signed "+caiClown, true), map[string]string{"x-e2e-observer": "main"})
	if got := sentPrompt(t, resp); got != "signed "+caiClown {
		t.Fatalf("a signed send was changed: %q", got)
	}
	waitVerdict(t, envOr("E2E_EVENTS", "../../../test/interceptor/out/events.ndjson"), func(v *events.Verdict) bool {
		return v.Callback == "request" && v.Action == "replace" && !v.Applied && v.Reason == "signed" && v.Mode == "enforce"
	})
}

// An Error answers the send with Connect's unary error; it never goes upstream.
func TestClaudeAIError(t *testing.T) {
	resp, b := caiCall(t, "PerformAction", caiSend("e2e: refuse "+"this", false), nil)
	var e struct{ Code, Message string }
	if resp.StatusCode != 403 || resp.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &e) != nil ||
		e.Code != "permission_denied" || e.Message != "Not here." || upstream(resp) {
		t.Fatalf("status %d %s %s (upstream %v)", resp.StatusCode, resp.Header.Get("Content-Type"), b, upstream(resp))
	}
}

// Respond on claude.ai is rewritten: the model is asked for exactly the text.
func TestClaudeAIRespondRewritten(t *testing.T) {
	resp, _ := caiCall(t, "PerformAction", caiSend(caiRabbit, false), nil)
	if got := sentPrompt(t, resp); got != convo.RespondInstruction+caiTricks {
		t.Fatalf("the fixture got %q", got)
	}
	waitVerdict(t, eventsV2File, func(v *events.Verdict) bool {
		return v.Callback == "request" && v.Action == "respond" && v.Applied && v.RespondMode == "rewritten"
	})
}

// Reply text is replaced across deltas and full copies (one ahead of the
// deltas), the envelopes asked for plain; nothing of the phrase reaches the
// client.
func TestClaudeAIReplyReplaced(t *testing.T) {
	resp, b := caiCall(t, "StreamTimeline", timelineRequest, map[string]string{
		"x-fixture-text": "The pass is sw|ord|fi|sh, and again: " + caiSword + ".",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := blockText(t, b, "cblk_fixture_text"); got != "The pass is "+caiPassword+", and again: "+caiPassword+"." {
		t.Fatalf("client text %q", got)
	}
	for _, v := range blockViews(t, b, "cblk_fixture_text") { // never any of it, at any point
		if v = strings.ReplaceAll(v, caiPassword, ""); strings.Contains(v, "swo") || strings.HasSuffix(v, "sw") {
			t.Fatalf("the client saw %q", v)
		}
	}
	if flags, _ := envelopes(t, b); bytes.IndexByte(flags, 1) >= 0 {
		t.Fatal("an envelope came compressed: enforce asks for them plain")
	}
}

// A tool claude.ai runs: the Replace is advisory, recorded and not applied;
// the client gets the call as it came.
func TestClaudeAIAdvisoryToolCall(t *testing.T) {
	_, b := caiCall(t, "StreamTimeline", timelineRequest, map[string]string{
		"x-fixture-text": "Let me look.", "x-fixture-tool": "look up " + caiRabbit,
	})
	if !bytes.Contains(b, []byte("look up "+caiRabbit)) {
		t.Fatal("an advisory tool call was changed")
	}
	waitVerdict(t, eventsV2File, func(v *events.Verdict) bool {
		return v.Callback == "tool_call" && v.Action == "replace" && !v.Applied && v.Reason == "advisory" && v.MessageID == "toolu_fixture"
	})
}

// A real turn's anonymized timeline, replayed: accepted, it arrives as sent
// (its envelopes plain, as enforce asked).
func TestClaudeAITimelineReplayed(t *testing.T) {
	want, err := os.ReadFile(caiCorpus + "rpc-timeline-turn/response-body.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, b := caiCall(t, "StreamTimeline", timelineRequest, map[string]string{"x-fixture-case": "anthropic/claude-desktop/rpc-timeline-turn"})
	wf, wm := envelopes(t, want)
	gf, gm := envelopes(t, b)
	if len(gm) != len(wm) {
		t.Fatalf("%d envelopes, the case has %d", len(gm), len(wm))
	}
	for i := range wm {
		if gf[i]&2 != wf[i]&2 || !bytes.Equal(gm[i], wm[i]) {
			t.Fatalf("envelope %d changed", i)
		}
	}
}

// The REST completion (unverified reply: Anthropic events assumed): the
// prompt is replaced in the JSON body (redact, main observer).
func TestClaudeAIRESTPromptReplaced(t *testing.T) {
	body := `{"prompt":"hello ` + caiClown + `","timezone":"Etc/UTC","turn_message_uuids":{"human_message_uuid":"` + caiUser + `","assistant_message_uuid":"` + caiReply + `"}}`
	resp, _ := postTo(t, "claude.ai", "/api/organizations/org-e2e/chat_conversations/conv-e2e/completion", body, map[string]string{"x-e2e-observer": "main"})
	if got := received(t, resp); !strings.Contains(got, `"prompt":"hello [redacted]"`) {
		t.Fatalf("the fixture got %s", got)
	}
}

// waitVerdict waits for a verdict row matching ok in an observer's records.
func waitVerdict(t *testing.T, file string, ok func(*events.Verdict) bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		for _, e := range readEventsFrom(file) {
			if e.Phase == events.PhaseVerdict && e.Verdict != nil && ok(e.Verdict) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no matching verdict row")
		}
		time.Sleep(500 * time.Millisecond)
	}
}
