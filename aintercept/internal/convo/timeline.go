package convo

import (
	"encoding/binary"
	"encoding/json"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// claude.ai's timeline: a StreamTimeline's reply, one conversation's live
// channel (Connect server-streaming, binary protobuf envelopes). It carries
// every turn of the conversation while it's open, replays the finished ones
// when it opens, and other windows on the conversation get the same on their
// own calls. Each frame is {1: update, …}; the updates AIntercept reads:
//
//	1 entities, as full snapshots: {2 conversation, 3 message {1 id, 3 sender (1 user, 2 assistant)},
//	  4 group {1 id, 2 message}, 5 block {1 id, 2 group, 4 done, 9 text, 10 {1 kind: 1 thinking, 2 text, 3 tool}},
//	  7 control request {1 id, 3 {1 state, 11 tool_use id, 13 {1 tool, 2 input JSON}}}}
//	2 a delta on one block: {1 block id, 2 text appended, 4 citation start {4 offset into the text}}
//
// A text block grows by deltas, and its full text so far is re-sent now and
// then in a snapshot, sometimes ahead of the deltas (the text past what the
// deltas built is new). So the block's text is held piece by piece as for
// any reply, a snapshot's new text is a piece of its own, and every frame
// that repeats the block's text (a snapshot, a citation's offset) goes out
// saying what the client has (timelineWire). Finished blocks replayed when
// the channel opens are decided whole, the same way, with the same ids.
//
// Every tool on claude.ai runs on its servers: its calls are told to
// OnToolCall as advisory (a tool block once it's finished, a control
// request asking the user while it's pending). Thinking reaches the client
// only as summaries: one opaque part per block.

// Block kinds (a block's field 10.1).
const (
	tlThinking = 1
	tlText     = 2
	tlTool     = 3
)

// Citation offset units, as matched against the text (held.unit).
const (
	unitBytes = 1 + iota
	unitRunes
	unitUTF16
)

type timelineState struct {
	sender  map[string]uint64 // message id → 1 user, 2 assistant
	message map[string]string // group id → message id
	group   map[string]string // block id → group id
	orig    map[string]string // block id → the server's text so far
	told    map[string]bool   // opaque parts and tool calls told
	frozen  map[string]bool   // messages a Respond ended
	client  map[string]string // block id → the client's text, as of its last decision
}

func (s *Stream) tlState() *timelineState {
	if s.tl == nil {
		s.tl = &timelineState{sender: map[string]uint64{}, message: map[string]string{}, group: map[string]string{},
			orig: map[string]string{}, told: map[string]bool{}, frozen: map[string]bool{},
			client: map[string]string{}}
	}
	return s.tl
}

// ConnectFrame encodes a message as a Connect envelope, uncompressed: name
// "end" is the end-of-stream message (JSON). Nil data is nothing.
func ConnectFrame(name string, data []byte) []byte {
	if data == nil {
		return nil
	}
	flags := byte(0)
	if name == "end" {
		flags = 2
	}
	out := make([]byte, 5, 5+len(data))
	out[0] = flags
	binary.BigEndian.PutUint32(out[1:], uint32(len(data)))
	return append(out, data...)
}

// blockMessage is the message a block belongs to ("" when the channel hasn't
// said).
func (t *timelineState) blockMessage(blk string) string { return t.message[t.group[blk]] }

// textID is a text or thinking block's id: its message's and its own.
func (t *timelineState) textID(blk string) string { return t.blockMessage(blk) + ":" + blk }

// assistant reports whether a block is the model's (the user's own message
// comes back on the channel too); unknown counts as the model's.
func (t *timelineState) assistant(blk string) bool {
	return t.sender[t.blockMessage(blk)] != 1
}

func (s *Stream) timeline(name string, data, raw []byte) []byte {
	h := held{name: name, data: data, wire: raw}
	if name == "end" {
		return s.after(s.endText(), h)
	}
	t := s.tlState()
	upd, ok := pbGet(data, 1)
	if !ok {
		return s.pass(h)
	}
	var out []byte
	if d, ok := pbGet(upd, 2); ok { // a delta on one block
		blk := pbString(d, 1)
		if t.frozen[t.blockMessage(blk)] {
			return nil // a Respond ended the message
		}
		if text, ok := pbGet(d, 2); ok && t.assistant(blk) && s.dec.Text != nil {
			t.orig[blk] += string(text)
			out := s.openBlock(blk)
			if s.ended {
				return out
			}
			return append(out, s.piece(textKey{item: blk}, t.textID(blk), string(text), h)...)
		}
		if c, ok := pbGet(d, 4); ok && s.text != nil && s.text.key.item == blk {
			if off, ok := pbUint(c, 4); ok {
				h.fix, h.unit = true, unitOf(t.orig[blk], int(off))
			}
		}
		return s.pass(h)
	}
	ents, ok := pbGet(upd, 1)
	if !ok {
		return s.pass(h)
	}
	for _, m := range pbAll(ents, 3) {
		if sender, ok := pbUint(m, 3); ok {
			t.sender[pbString(m, 1)] = sender
		}
	}
	for _, g := range pbAll(ents, 4) {
		if msg := pbString(g, 2); msg != "" {
			t.message[pbString(g, 1)] = msg
		}
	}
	for _, b := range pbAll(ents, 5) {
		blk := pbString(b, 1)
		if g := pbString(b, 2); g != "" {
			t.group[blk] = g
		}
		kind, _ := pbUint(b, 10, 1)
		done := pbHas(b, 4)
		switch {
		case !t.assistant(blk):
		case kind == tlThinking:
			if id := t.textID(blk); !t.told[id] {
				t.told[id] = true
				s.opaque(id)
			}
		case kind == tlTool && (done || pbHas(b, 9)):
			s.advisory(pbString(b, 41), pbString(b, 40), toolInput(b))
		case kind == tlText && t.frozen[t.blockMessage(blk)]:
			s.freezeBlock(blk)
		case kind == tlText && s.dec.Text != nil:
			text, has := pbGet(b, 9)
			if has {
				out = append(out, s.snapshot(blk, string(text))...)
				if s.ended {
					return out
				}
			}
			if done && s.text != nil && s.text.key.item == blk {
				out = append(out, s.endText()...)
			}
		}
	}
	for _, c := range pbAll(ents, 7) {
		if st, _ := pbUint(c, 3, 1); st == 1 { // pending: it asks the user
			in := pbString(c, 3, 13, 2)
			if !json.Valid([]byte(in)) {
				in = "{}"
			}
			s.advisory(pbString(c, 3, 11), pbString(c, 3, 13, 1), in)
		}
	}
	h.fix = true
	return append(out, s.pass(h)...)
}

// snapshot takes a text block's full text so far: what's past the text
// already seen is a piece of its own (out with the frame that carries it).
func (s *Stream) snapshot(blk, text string) []byte {
	t := s.tl
	seen := t.orig[blk]
	switch {
	case text == seen:
		return nil
	case strings.HasPrefix(text, seen):
	default: // it doesn't extend what came: decided afresh
		var out []byte
		if s.text != nil && s.text.key.item == blk {
			out = s.endText()
		}
		delete(s.texts, blk)
		seen = ""
		t.orig[blk] = ""
		if s.ended {
			return out
		}
		return append(out, s.snapshotPiece(blk, text)...)
	}
	return s.snapshotPiece(blk, text[len(seen):])
}

// snapshotPiece holds new text a snapshot carried. The piece has no frame
// of its own: the snapshot, right behind it, carries it (as decided, when it
// goes out: timelineWire).
func (s *Stream) snapshotPiece(blk, piece string) []byte {
	t := s.tl
	t.orig[blk] += piece
	h := held{}
	out := s.openBlock(blk)
	if s.ended {
		return out
	}
	return append(out, s.piece(textKey{item: blk}, t.textID(blk), piece, h)...)
}

// openBlock makes blk the block being decided: the one open is decided as
// it stands, and a block seen before carries on from the client's text of it.
func (s *Stream) openBlock(blk string) []byte {
	if s.text != nil && s.text.key.item == blk {
		return nil
	}
	out := s.endText()
	if s.ended {
		return out
	}
	t := s.tl
	tb := &textBlock{key: textKey{item: blk}, id: t.textID(blk)}
	if prev, ok := t.client[blk]; ok {
		tb.released.WriteString(prev)
		_, tb.changed = s.texts[blk]
	}
	s.text = tb
	return out
}

// advisory tells OnToolCall of a tool call claude.ai runs, once.
func (s *Stream) advisory(id, name, args string) {
	t := s.tl
	if id == "" || t.told["tool:"+id] || s.dec.ToolCall == nil {
		return
	}
	t.told["tool:"+id] = true
	s.dec.ToolCall(ToolCall{ID: id, Name: name, Arguments: args, Advisory: true})
}

// toolInput is a tool block's input (field 25.28: key and value pairs) as a
// JSON object.
func toolInput(b []byte) string {
	in := map[string]string{}
	if kv, ok := pbGet(b, 25, 28); ok {
		for _, p := range pbAll(kv, 1) {
			in[pbString(p, 1)] = pbString(p, 2)
		}
	}
	js, _ := json.Marshal(in)
	return string(js)
}

// freeze ends a message's text where a Respond replaced it: later pieces of
// its blocks are dropped, and their snapshots say what the client has.
func (s *Stream) freeze(blk string) {
	t := s.tlState()
	t.frozen[t.blockMessage(blk)] = true
}

// freezeBlock is a block of a message a Respond ended: its text is gone.
func (s *Stream) freezeBlock(blk string) {
	if s.text != nil && s.text.key.item == blk {
		return
	}
	if _, ok := s.texts[blk]; !ok {
		s.texts[blk] = map[int]string{0: ""}
	}
}

// timelineDelta is a delta frame carrying text instead (nil for none).
func timelineDelta(data []byte, text string) []byte {
	if data == nil {
		return nil
	}
	out, err := pbSet(data, []pbStep{{1, 0}, {2, 0}, {2, 0}}, []byte(text))
	if err != nil {
		return nil
	}
	return out
}

// timelineWire is a held frame as it goes out: every block's text where the
// client's differs (the open block's is client, a finished one's as
// decided), a citation's offset into the client's text. Unchanged, the
// frame's bytes as received.
func (s *Stream) timelineWire(h held, client string) []byte {
	open := ""
	if s.text != nil {
		open = s.text.key.item
	}
	textFor := func(blk string, now string) (string, bool) {
		if blk == open && s.text != nil {
			return client, client != now
		}
		if v, ok := s.texts[blk][0]; ok {
			return v, v != now
		}
		return now, false
	}
	changed := false
	data, err := pbMap(h.data, func(num, typ, nth int, upd []byte) ([]byte, bool, error) {
		if num != 1 || typ != pbLen {
			return upd, true, nil
		}
		return kept(pbMap(upd, func(num, typ, nth int, v []byte) ([]byte, bool, error) {
			switch {
			case typ != pbLen:
			case num == 1: // entities
				return kept(pbMap(v, func(num, typ, nth int, e []byte) ([]byte, bool, error) {
					if num != 5 || typ != pbLen {
						return e, true, nil
					}
					text, has := pbGet(e, 9)
					if !has {
						return e, true, nil
					}
					want, diff := textFor(pbString(e, 1), string(text))
					if !diff {
						return e, true, nil
					}
					changed = true
					return kept(pbSet(e, []pbStep{{9, 0}}, []byte(want)))
				}))
			case num == 2 && h.unit != 0: // a citation's offset
				blk := pbString(v, 1)
				c, _ := pbGet(v, 4)
				off, _ := pbUint(c, 4)
				want, _ := textFor(blk, "")
				if n := unitLen(want, h.unit); uint64(n) != off {
					changed = true
					return kept(pbSet(v, []pbStep{{4, 0}, {4, 0}}, pbEncodeVarint(uint64(n))))
				}
			}
			return v, true, nil
		}))
	})
	if err != nil || !changed {
		return h.wire
	}
	return s.frame(h.name, data)
}

// kept is a rewritten value, kept, for pbMap.
func kept(b []byte, err error) ([]byte, bool, error) { return b, true, err }

// unitOf is the unit an offset into text is in, when it's the text's end
// (citations start where the text has got to); 0 when it isn't.
func unitOf(text string, off int) int {
	for _, u := range []int{unitBytes, unitRunes, unitUTF16} {
		if unitLen(text, u) == off {
			return u
		}
	}
	return 0
}

// unitLen is text's length in a unit.
func unitLen(text string, unit int) int {
	switch unit {
	case unitRunes:
		return utf8.RuneCountInString(text)
	case unitUTF16:
		return len(utf16.Encode([]rune(text)))
	}
	return len(text)
}
