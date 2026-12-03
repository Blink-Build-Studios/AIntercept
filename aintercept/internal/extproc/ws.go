package extproc

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/wsframe"
)

// wsMessageCap bounds one decoded WebSocket message (a Codex response.create
// carries the turn's input, like an HTTP request body).
const wsMessageCap = reqBufferCap

// maxWSMessageTypes bounds the per-connection message-type tally.
const maxWSMessageTypes = 64

// A connection chosen for a schema sample (events.SampleWebSocket: its
// endpoint isn't in the catalog, or is backlog) keeps the first message of
// each type and direction, cut to wsSampleMessageCap, at most
// wsSampleTypes of them: one response buffer's worth (512 KiB) at most per
// connection, charged to the memory budget. Its structure is read at close,
// on the drain goroutine (events.SampleIfUnrecognized).
const (
	wsSampleMessageCap = 16 << 10
	wsSampleTypes      = 32
)

// wsSample is a connection's kept messages.
type wsSample struct {
	msgs  []events.WSMessageSample
	seen  map[string]bool // direction:type
	bytes int
}

// keep copies the first message of its type and direction.
func (s *wsSample) keep(up bool, typ string, m wsframe.Message) {
	key := fmt.Sprint(up) + ":" + typ
	if s.seen[key] || len(s.msgs) >= wsSampleTypes {
		return
	}
	s.seen[key] = true
	p := m.Payload
	cut := m.Truncated
	if len(p) > wsSampleMessageCap {
		p, cut = p[:wsSampleMessageCap], true
	}
	cp := append([]byte(nil), p...)
	s.bytes += len(cp)
	s.msgs = append(s.msgs, events.WSMessageSample{Up: up, Type: typ, Payload: cp, Truncated: cut})
}

// wsState tracks one upgraded WebSocket connection. Bytes in both directions
// go through a decoder; complete messages are assembled into model turns
// (client response.create … server response.completed), each emitted as a
// complete row that the normal extractors parse, as for an HTTP model call.
type wsState struct {
	up, down   *wsframe.Decoder // client→server, server→client
	ext        wsframe.Extensions
	started    time.Time
	conn       events.WSConnection
	turn       *wsTurn
	turnsTotal int
	sample     *wsSample // nil: the connection isn't sampled
}

// wsTurn is one model turn in progress.
type wsTurn struct {
	req       []byte // the client's response.create message
	resp      []byte // server events, SSE-framed ("data: {...}\n\n") for the extractors
	respTrunc bool
}

func newWSState(respHeaders map[string]string) *wsState {
	ext := wsframe.ParseExtensions(respHeaders["sec-websocket-extensions"])
	return &wsState{
		up:      wsframe.NewDecoder(ext.Deflate, ext.ClientNoContextTakeover, wsMessageCap),
		down:    wsframe.NewDecoder(ext.Deflate, ext.ServerNoContextTakeover, wsMessageCap),
		ext:     ext,
		started: time.Now(),
		conn:    events.WSConnection{Deflate: ext.Deflate, MessageTypes: map[string]int{}},
	}
}

// wsFeed decodes a body chunk of an upgraded connection.
func (srv *Server) wsFeed(st *streamState, dir events.Direction, chunk []byte) {
	ws := st.ws
	if ws.conn.Closed {
		// The connection row has been emitted; bytes after it (a client's
		// close reply, a late ping) aren't recorded.
		return
	}
	dec := ws.down
	if dir == events.DirInbound {
		dec = ws.up
		ws.conn.BytesUp += len(chunk)
	} else {
		ws.conn.BytesDown += len(chunk)
	}
	if dec.Broken() || len(chunk) == 0 {
		return
	}
	msgs, err := dec.Feed(chunk)
	if err != nil {
		ws.conn.Undecodable = true
	}
	for _, m := range msgs {
		srv.wsMessage(st, dir, m)
	}
}

// wsMessage folds one decoded message into the connection and current turn.
func (srv *Server) wsMessage(st *streamState, dir events.Direction, m wsframe.Message) {
	ws := st.ws
	if dir == events.DirInbound {
		ws.conn.MessagesUp++
	} else {
		ws.conn.MessagesDown++
	}
	if m.Opcode == wsframe.OpClose {
		ws.conn.CloseCode = m.CloseCode
		return
	}
	if m.Opcode != wsframe.OpText && m.Opcode != wsframe.OpBinary {
		return // ping / pong
	}
	typ := messageType(m.Payload)
	if !m.Truncated {
		if dir == events.DirInbound && typ == "response.create" {
			// Its OnTurnStart before its OnRequest, as in enforce. Its number:
			// the turns so far, the one still open (this request ends it), and
			// this one.
			n := ws.turnsTotal + 1
			if ws.turn != nil {
				n++
			}
			srv.observeTurn(st, n, m.Payload)
		}
		srv.observeWSMessage(st, dir, m)
	}
	if m.Truncated {
		ws.conn.TruncatedMessages++
	}
	key := string(dir) + ":" + typ
	if _, ok := ws.conn.MessageTypes[key]; ok || len(ws.conn.MessageTypes) < maxWSMessageTypes {
		ws.conn.MessageTypes[key]++
	}
	if ws.sample != nil && len(m.Payload) > 0 {
		st := typ
		switch {
		case typ != "<non-json>":
			st = events.SampleTypeName(typ)
		case m.Opcode == wsframe.OpBinary:
			st = "binary"
		default:
			st = "text"
		}
		ws.sample.keep(dir == events.DirInbound, st, m)
	}

	switch {
	case dir == events.DirInbound && typ == "response.create":
		// A new turn. One at a time per connection; an unfinished one is
		// emitted as-is (it may lack usage).
		srv.wsEmitTurn(st)
		ws.turn = &wsTurn{req: m.Payload}
		srv.wsTurnStart(st, m.Payload)
	case dir == events.DirOutbound && ws.turn != nil:
		// Streaming text/argument fragments carry content and nothing the
		// extractors read; the completed items and response carry the rest.
		if !strings.HasSuffix(typ, ".delta") {
			frame := append(append([]byte("data: "), m.Payload...), '\n', '\n')
			if finalEvents[typ] && len(ws.turn.resp)+len(frame) > respBufferCap && len(frame) <= finalEventCap {
				// The turn's usage and outcome: kept past the cap, on a line of its
				// own (the buffer may end mid-frame where the cap cut it).
				ws.turn.resp = append(append(ws.turn.resp, '\n', '\n'), frame...)
				ws.turn.respTrunc = true
			} else {
				ws.turn.resp, ws.turn.respTrunc = appendCapped(ws.turn.resp, frame, ws.turn.respTrunc, respBufferCap)
			}
		}
		switch typ {
		case "response.completed", "response.failed", "response.incomplete", "error":
			srv.wsEmitTurn(st)
		}
	}
}

// wsTurnStart emits the start of the turn a response.create opens, so a turn
// still streaming can be shown. Its identity (the turn's Codex metadata, model)
// is read from a copy of the request on the drain goroutine, off this path.
func (srv *Server) wsTurnStart(st *streamState, req []byte) {
	e := events.Event{
		Phase:         events.PhaseWSTurnStart,
		Transport:     events.TransportWebSocket,
		WSTurn:        st.ws.turnsTotal + 1,
		InterceptMode: st.interceptMode(),
		Host:          st.host,
		Method:        st.method,
		Path:          st.path,
		KeyHash:       st.keyHash,
		KeyHint:       st.keyHint,
		Auth:          st.auth,
		IP:            st.ip,
		Synthetic:     st.synthetic,
	}
	cp := append([]byte(nil), req...)
	e.AttachBodies(cp, nil, "", nil)
	srv.budget.Add(int64(len(cp)))
	e.Hold(int64(len(cp)))
	e.AttachRequestHeaders(withoutTurnMetadata(st.reqHeaders))
	srv.offer(st, e)
}

// withoutTurnMetadata is the upgrade request's headers without its
// x-codex-turn-metadata: per-turn identity is in each response.create body.
func withoutTurnMetadata(h map[string]string) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if !strings.EqualFold(k, "x-codex-turn-metadata") {
			out[k] = v
		}
	}
	return out
}

// wsEmitTurn emits the current turn as a complete row (transport websocket),
// parsed downstream by the same extractors as an HTTP model call.
func (srv *Server) wsEmitTurn(st *streamState) {
	ws := st.ws
	t := ws.turn
	if t == nil {
		return
	}
	ws.turn = nil
	ws.turnsTotal++
	e := events.Event{
		Phase:         events.PhaseComplete,
		Transport:     events.TransportWebSocket,
		WSTurn:        ws.turnsTotal,
		InterceptMode: st.interceptMode(),
		Host:          st.host,
		Method:        st.method,
		Path:          st.path,
		Status:        st.status,
		KeyHash:       st.keyHash,
		KeyHint:       st.keyHint,
		Auth:          st.auth,
		IP:            st.ip,
		ProviderOrgID: events.ProviderOrgID(st.respHeaders),
		Synthetic:     st.synthetic,
		EndOfStream:   true,
	}
	e.AttachBodies(t.req, t.resp, "", st.respHeaders)
	srv.handOff(st, &e, len(t.req)+len(t.resp))
	// Per-turn identity is in the response.create body (client_metadata);
	// the upgrade request's copy is from when the connection opened.
	e.AttachRequestHeaders(withoutTurnMetadata(st.reqHeaders))
	srv.offer(st, e)
}

// wsClose finishes the connection: any unfinished turn, then one
// ws_connection row summarizing it.
func (srv *Server) wsClose(st *streamState) {
	ws := st.ws
	if ws == nil || ws.conn.Closed {
		return
	}
	srv.wsEmitTurn(st)
	ws.conn.Closed = true
	ws.conn.Turns = ws.turnsTotal
	ws.conn.DurationMS = time.Since(ws.started).Milliseconds()
	conn := ws.conn
	// The row is serialized on another goroutine; give it its own map.
	conn.MessageTypes = maps.Clone(ws.conn.MessageTypes)
	e := events.Event{
		Phase:         events.PhaseWSConnection,
		Transport:     events.TransportWebSocket,
		Host:          st.host,
		Method:        st.method,
		Path:          st.path,
		Status:        st.status,
		KeyHash:       st.keyHash,
		KeyHint:       st.keyHint,
		Auth:          st.auth,
		IP:            st.ip,
		ProviderOrgID: events.ProviderOrgID(st.respHeaders),
		Synthetic:     st.synthetic,
		WebSocket:     &conn,
		InterceptMode: st.interceptMode(),
	}
	// Run the header-based extraction (client/provider maps, account,
	// device/session from the upgrade's turn metadata); no bodies.
	e.AttachBodies(nil, nil, "", st.respHeaders)
	e.AttachRequestHeaders(st.reqHeaders)
	if s := ws.sample; s != nil && len(s.msgs) > 0 {
		e.AttachWSMessages(s.msgs)
		srv.handOff(st, &e, s.bytes)
		ws.sample = nil
	}
	srv.offer(st, e)
}

// leadingType matches a JSON object whose first member is "type", as in
// every OpenAI Realtime/Responses WebSocket event.
var leadingType = regexp.MustCompile(`^\s*\{\s*"type"\s*:\s*"([^"\\]{1,128})"`)

// smallMessage is the size below which a message's type is read by fully
// parsing it (any key order); larger messages use the leading-key match.
const smallMessage = 64 << 10

// messageType returns a message's JSON "type" without parsing a large
// payload on the stream goroutine: "<non-json>" when there is none.
func messageType(p []byte) string {
	if m := leadingType.FindSubmatch(p); m != nil {
		return string(m[1])
	}
	if len(p) <= smallMessage {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(p, &head) == nil && head.Type != "" {
			return head.Type
		}
	}
	return "<non-json>"
}
