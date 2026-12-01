package convo

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// claude.ai's timeline (StreamTimeline): text by deltas and full copies,
// citations, replays, thinking, tools. Synthetic frames in the real shapes.

const tlMsg = "88888888-8888-4888-8888-888888888888"

func tlEnts(ents ...[]byte) []byte {
	var e []byte
	for _, x := range ents {
		e = append(e, x...)
	}
	return pbm(1, pbm(10, pbm(1, "cursor"), 11, 1, 1, e))
}

func entMsg(id string, sender int) []byte { return pbm(3, pbm(1, id, 3, sender)) }
func entGroup(id, msg string) []byte      { return pbm(4, pbm(1, id, 2, msg)) }

// entBlock is a block snapshot: kind, its text so far (nil: none), done.
func entBlock(id, group string, kind int, text *string, done bool, extra ...any) []byte {
	kv := []any{1, id, 2, group}
	if done {
		kv = append(kv, 4, 1)
	}
	if text != nil {
		kv = append(kv, 9, *text)
	}
	kv = append(kv, 10, pbm(1, kind))
	return pbm(5, pbm(append(kv, extra...)...))
}

func tlDelta(blk, text string) []byte { return pbm(1, pbm(2, pbm(1, blk, 2, text))) }
func tlCite(blk string, off int) []byte {
	return pbm(1, pbm(2, pbm(1, blk, 4, pbm(1, "cite-1", 4, off))))
}
func heartbeat() []byte   { return pbm(1, pbm(6, pbm(1, 8))) }
func sp(s string) *string { return &s }

// clientView applies the frames a client got: block texts by id, and the
// citations' offsets.
type clientView struct {
	text  map[string]string
	cites []uint64
}

func view(t *testing.T, wire []byte) clientView {
	t.Helper()
	v := clientView{text: map[string]string{}}
	for i := 0; i < len(wire); {
		if i+5 > len(wire) {
			t.Fatalf("a cut envelope at %d", i)
		}
		n := int(binary.BigEndian.Uint32(wire[i+1:]))
		p := wire[i+5 : i+5+n]
		i += 5 + n
		if wire[i-5-n] != 0 {
			continue
		}
		upd, _ := pbGet(p, 1)
		if d, ok := pbGet(upd, 2); ok {
			if s, ok := pbGet(d, 2); ok {
				v.text[pbString(d, 1)] += string(s)
			}
			if c, ok := pbGet(d, 4); ok {
				off, _ := pbUint(c, 4)
				v.cites = append(v.cites, off)
			}
		}
		if e, ok := pbGet(upd, 1); ok {
			for _, b := range pbAll(e, 5) {
				if s, ok := pbGet(b, 9); ok {
					v.text[pbString(b, 1)] = string(s)
				}
			}
		}
	}
	return v
}

// redactor replaces "secret" in reply text (holding a tail that could still
// become it), and records what it was asked.
type redactor struct {
	asked   []TextPiece
	tools   []ToolCall
	opaque  []string
	respond bool
}

func (r *redactor) deciders() Deciders {
	return Deciders{
		Text: func(p TextPiece) Answer {
			r.asked = append(r.asked, p)
			if r.respond && strings.Contains(p.Pending, "secret") {
				return Answer{Verdict: Respond, Text: "[answered]"}
			}
			keep := 0
			if !p.Done {
				for k := len("secret") - 1; k > 0; k-- {
					if strings.HasSuffix(p.Pending, "secret"[:k]) {
						keep = k
						break
					}
				}
			}
			if strings.Contains(p.Pending, "secret") {
				head := p.Pending[:len(p.Pending)-keep]
				return Answer{Verdict: Replace, Text: strings.ReplaceAll(head, "secret", "[x]"), Keep: keep}
			}
			return Answer{Keep: keep}
		},
		ToolCall: func(tc ToolCall) Answer {
			r.tools = append(r.tools, tc)
			return Answer{Verdict: Replace, Arguments: `{"changed":true}`}
		},
		Opaque: func(id string) { r.opaque = append(r.opaque, id) },
	}
}

func feedTimeline(s *Stream, frames ...[]byte) (in, out []byte) {
	for _, f := range frames {
		w := ConnectFrame("", f)
		in = append(in, w...)
		out = append(out, s.Feed("", f, w)...)
		out = append(out, s.Pump()...)
	}
	return in, append(out, s.Flush()...)
}

func liveTurn() [][]byte {
	return [][]byte{
		tlEnts(entMsg(userMsgID, 1), entGroup("dgrp_u", userMsgID), entBlock("cblk_u", "dgrp_u", tlText, sp("tell me the secret"), true)),
		heartbeat(),
		tlEnts(entMsg(tlMsg, 2), entGroup("dgrp_a", tlMsg), entBlock("cblk_a", "dgrp_a", tlText, sp("The"), false)),
		tlDelta("cblk_a", " sec"),
		heartbeat(),
		tlDelta("cblk_a", "ret is "),
		tlCite("cblk_a", len("The secret is ")),
		tlEnts(entBlock("cblk_a", "dgrp_a", tlText, sp("The secret is out, and "), false)), // a full copy, ahead of the deltas
		tlDelta("cblk_a", "the secret stays."),
		tlEnts(entBlock("cblk_a", "dgrp_a", tlText, sp("The secret is out, and the secret stays."), true)),
		pbm(1, pbm(14, pbm(1, "x"))),
	}
}

func TestTimelineAcceptIsByteForByte(t *testing.T) {
	r := &redactor{}
	dec := r.deciders()
	dec.Text = func(p TextPiece) Answer { r.asked = append(r.asked, p); return Answer{} }
	in, out := feedTimeline(NewStream(FormatClaudeAITimeline, ConnectFrame, dec), liveTurn()...)
	if !bytes.Equal(in, out) {
		t.Fatalf("accepted timeline changed: %d bytes in, %d out", len(in), len(out))
	}
	var all string
	for _, p := range r.asked {
		if p.ID != tlMsg+":cblk_a" {
			t.Fatalf("asked about %q (the user's own text is never asked about)", p.ID)
		}
		all += p.Pending
	}
	if all != "The secret is out, and the secret stays." {
		t.Fatalf("asked about %q", all)
	}
}

func TestTimelineReplaceAcrossPiecesAndCopies(t *testing.T) {
	r := &redactor{}
	_, out := feedTimeline(NewStream(FormatClaudeAITimeline, ConnectFrame, r.deciders()), liveTurn()...)
	v := view(t, out)
	if got := v.text["cblk_a"]; got != "The [x] is out, and the [x] stays." {
		t.Fatalf("client text %q", got)
	}
	if strings.Contains(string(out), "The secret") || strings.Contains(string(out), "the secret stays") || strings.Contains(string(out), "ret is") {
		t.Fatal("the phrase reached the client")
	}
	if v.text["cblk_u"] != "tell me the secret" {
		t.Fatal("the user's own message was changed")
	}
	if len(v.cites) != 1 || v.cites[0] != uint64(len("The [x] is ")) {
		t.Fatalf("citation offsets %v, want into the client's text", v.cites)
	}
}

func TestTimelineReplayDecidedWhole(t *testing.T) {
	r := &redactor{}
	s := NewStream(FormatClaudeAITimeline, ConnectFrame, r.deciders())
	open := tlEnts(entMsg(tlMsg, 2), entGroup("dgrp_a", tlMsg),
		entBlock("cblk_think", "dgrp_a", tlThinking, nil, true),
		entBlock("cblk_tool", "dgrp_a", tlTool, sp("result"), true, 40, "web_fetch", 41, "toolu_1", 25, pbm(28, pbm(1, kvp("url", "u")))),
		entBlock("cblk_a", "dgrp_a", tlText, sp("a secret, replayed"), true))
	_, out := feedTimeline(s, open, open) // two windows' worth: decided the same way each time
	v := view(t, out)
	if v.text["cblk_a"] != "a [x], replayed" {
		t.Fatalf("replayed text %q", v.text["cblk_a"])
	}
	if len(r.asked) != 1 || !r.asked[0].Done || r.asked[0].ID != tlMsg+":cblk_a" {
		t.Fatalf("asked %+v", r.asked)
	}
	if len(r.opaque) != 1 || r.opaque[0] != tlMsg+":cblk_think" {
		t.Fatalf("opaque %v", r.opaque)
	}
	if len(r.tools) != 1 || !r.tools[0].Advisory || r.tools[0].ID != "toolu_1" || r.tools[0].Name != "web_fetch" || r.tools[0].Arguments != `{"url":"u"}` {
		t.Fatalf("tool calls %+v", r.tools)
	}
	if !strings.Contains(string(out), "result") {
		t.Fatal("an advisory tool call was changed")
	}
}

func TestTimelineControlRequestAdvisory(t *testing.T) {
	r := &redactor{}
	cr := pbm(7, pbm(1, "99999999-9999-4999-8999-999999999999", 3, pbm(1, 1, 11, "toolu_2", 13, pbm(1, "mcp__x__send", 2, `{"to":"a"}`))))
	in, out := feedTimeline(NewStream(FormatClaudeAITimeline, ConnectFrame, r.deciders()), tlEnts(cr))
	if !bytes.Equal(in, out) || len(r.tools) != 1 || r.tools[0].Name != "mcp__x__send" || r.tools[0].Arguments != `{"to":"a"}` || !r.tools[0].Advisory {
		t.Fatalf("control request: %+v (frames changed: %v)", r.tools, !bytes.Equal(in, out))
	}
}

func TestTimelineRespondEndsTheMessageNotTheChannel(t *testing.T) {
	r := &redactor{respond: true}
	frames := liveTurn()
	frames = append(frames, heartbeat())
	_, out := feedTimeline(NewStream(FormatClaudeAITimeline, ConnectFrame, r.deciders()), frames...)
	v := view(t, out)
	if got := v.text["cblk_a"]; strings.Contains(got, "secret") || !strings.Contains(got, "[answered]") {
		t.Fatalf("client text %q", got)
	}
	if !bytes.HasSuffix(out, ConnectFrame("", heartbeat())) {
		t.Fatal("the channel ended")
	}
}
