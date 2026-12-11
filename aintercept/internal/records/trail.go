package records

import (
	"strconv"
	"strings"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// A call's trail (docs/PIPELINE.md §2.1, "The trail"): the phases the
// observer saw for it, in the order they first came, on its call_start (so
// far) and call_end records and its calls row. trace_call (docs/MCP.md)
// reads it. One token per phase, separated by spaces; times are milliseconds
// since the call's first row:
//
//	H@t         request headers (H! when they ended the request: no body)
//	Bn/b@t0-t1  request body: n chunks, b bytes, first and last at t0, t1
//	            (B…! when a chunk ended the stream; @t0 alone when t0 = t1)
//	hS@t        response headers with status S (h…! when no body followed)
//	bn/b@t0-t1  response body, as B
//	Tn@t0-t1    WebSocket turns started on the connection
//	C@t         complete    D@t  disconnect    W@t  WebSocket closed
//	C:e@t, D:e@t  the same, for a call that didn't complete: how it ended
//	            (events.End*: client_reset, upstream_reset, timeout)
//	+k          k more tokens, past maxTrailTokens
//
// For example "H@0 B2/4120!@12-40 h200@812 b57/80211!@815-5200 C@5210", or
// "H!@0 h200@30 b3/912@31-2400 C:client_reset@2410" for a stream the client
// cut off.
// Never a body or a header value: phases, flags, statuses, sizes and times.

const (
	maxTrailTokens = 12
	maxTrailBytes  = 512
)

type trailToken struct {
	kind   byte
	end    string // C, D: how the call ended, when it didn't complete
	eos    bool
	status int
	n      int64
	bytes  int64
	t0, t1 int64 // ms since the call's first row
}

type trail struct {
	started bool
	base    int64 // the first row's time, ns
	toks    []trailToken
	more    int
	// The aggregate tokens' places in toks (+1; 0: none yet).
	req, resp, turns int
}

// add folds one of the call's rows in.
func (t *trail) add(e *events.Event) {
	if !t.started {
		t.started, t.base = true, e.TimestampNS
	}
	ms := max(0, (e.TimestampNS-t.base)/1e6)
	switch e.Phase {
	case events.PhaseRequestHeaders:
		t.push(trailToken{kind: 'H', eos: e.EndOfStream, t0: ms})
	case events.PhaseResponseHeaders:
		t.push(trailToken{kind: 'h', eos: e.EndOfStream, status: e.Status, t0: ms})
	case events.PhaseRequestBodyChunk:
		t.agg(&t.req, 'B', e, ms)
	case events.PhaseResponseBodyChunk:
		t.agg(&t.resp, 'b', e, ms)
	case events.PhaseWSTurnStart:
		t.agg(&t.turns, 'T', e, ms)
	case events.PhaseComplete:
		if e.Transport != events.TransportWebSocket { // a turn's end: counted by its start
			t.push(trailToken{kind: 'C', end: e.End, t0: ms})
		}
	case events.PhaseDisconnect:
		t.push(trailToken{kind: 'D', end: e.End, t0: ms})
	case events.PhaseWSConnection:
		t.push(trailToken{kind: 'W', t0: ms})
	}
}

func (t *trail) push(tok trailToken) bool {
	if len(t.toks) >= maxTrailTokens {
		t.more++
		return false
	}
	t.toks = append(t.toks, tok)
	return true
}

// agg adds a row to its aggregate token (at, its place), starting it at its
// first row.
func (t *trail) agg(at *int, kind byte, e *events.Event, ms int64) {
	if *at == 0 {
		if !t.push(trailToken{kind: kind, t0: ms, t1: ms}) {
			return
		}
		*at = len(t.toks)
	}
	tok := &t.toks[*at-1]
	tok.n++
	tok.bytes += int64(e.Bytes)
	tok.t1 = ms
	tok.eos = tok.eos || e.EndOfStream
}

// String is the trail as recorded ("" with no rows).
func (t *trail) String() string {
	var b strings.Builder
	for i, tok := range t.toks {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteByte(tok.kind)
		switch tok.kind {
		case 'h':
			b.WriteString(strconv.Itoa(tok.status))
		case 'B', 'b':
			b.WriteString(strconv.FormatInt(tok.n, 10))
			b.WriteByte('/')
			b.WriteString(strconv.FormatInt(tok.bytes, 10))
		case 'T':
			b.WriteString(strconv.FormatInt(tok.n, 10))
		case 'C', 'D':
			if tok.end != "" && tok.end != events.EndComplete {
				b.WriteByte(':')
				b.WriteString(tok.end)
			}
		}
		if tok.eos {
			b.WriteByte('!')
		}
		b.WriteByte('@')
		b.WriteString(strconv.FormatInt(tok.t0, 10))
		if (tok.kind == 'B' || tok.kind == 'b' || tok.kind == 'T') && tok.n > 1 && tok.t1 != tok.t0 {
			b.WriteByte('-')
			b.WriteString(strconv.FormatInt(tok.t1, 10))
		}
	}
	if t.more > 0 {
		b.WriteString(" +")
		b.WriteString(strconv.Itoa(t.more))
	}
	s := b.String()
	if len(s) > maxTrailBytes { // never with maxTrailTokens tokens of real sizes; a bound all the same
		s = s[:strings.LastIndexByte(s[:maxTrailBytes], ' ')] + " +…"
	}
	return s
}
