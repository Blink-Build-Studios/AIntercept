package extproc

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"strings"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/convo"
)

// claude.ai's Connect-RPC (docs/INTERCEPTOR.md, "claude.ai"): a
// StreamTimeline's reply is a Connect server stream, whatever its
// content-type says (claude.ai labels some text/event-stream): envelopes of
// a flags byte (1 compressed, 2 the end of the stream) and a big-endian
// length. It's read envelope by envelope, never as SSE.

// connectEnvelope is one envelope: its flags, its message (decompressed)
// and its bytes as received.
type connectEnvelope struct {
	flags byte
	data  []byte
	raw   []byte
	bad   bool // compressed with an encoding that couldn't be read
}

// connectSplitter cuts a Connect stream into whole envelopes as chunks
// arrive.
type connectSplitter struct {
	pending []byte
}

// connectFrameCap bounds one envelope (a conversation's first frame replays
// it whole: up to 2 MB seen).
const connectFrameCap = enforceBodyCap

// feed adds a chunk and returns the envelopes it completes. over: an
// envelope claims more than the cap.
func (s *connectSplitter) feed(chunk []byte) (out []connectEnvelope, over bool) {
	s.pending = append(s.pending, chunk...)
	for len(s.pending) >= 5 {
		n := int(binary.BigEndian.Uint32(s.pending[1:5]))
		if n > connectFrameCap {
			return out, true
		}
		if len(s.pending) < 5+n {
			break
		}
		raw := append([]byte(nil), s.pending[:5+n]...)
		env := connectEnvelope{flags: raw[0], data: raw[5:], raw: raw}
		if env.flags&1 != 0 {
			if d, err := gunzip(env.data); err == nil {
				env.data = d
			} else {
				env.bad = true
			}
		}
		out = append(out, env)
		s.pending = s.pending[5+n:]
	}
	if len(s.pending) == 0 {
		s.pending = nil
	}
	return out, false
}

// rest returns and clears bytes that never completed an envelope.
func (s *connectSplitter) rest() []byte {
	r := s.pending
	s.pending = nil
	return r
}

func gunzip(b []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(zr, connectFrameCap+1))
}

// name is an envelope's name for convo.Stream: "end" for the end of the
// stream.
func (e connectEnvelope) name() string {
	if e.flags&2 != 0 {
		return "end"
	}
	return ""
}

// isConnectRPC reports whether a path is claude.ai's Connect-RPC.
func isConnectRPC(path string) bool { return strings.HasPrefix(path, "/claudeai-rpc/") }

// isConnectStream reports whether a request is a Connect stream (its
// content-type), as opposed to a unary call.
func isConnectStream(contentType string) bool {
	return strings.HasPrefix(contentType, "application/connect+")
}

// toolsConnect releases what a Connect stream's chunk lets go: its text
// and tool calls decided (convo.Stream on the timeline). Pending text is
// asked about when nothing more is waiting. A compressed envelope can't be
// re-encoded: from it on, the stream passes unevaluated (enforce asked for
// none: connect-accept-encoding removed). A refusal ends the stream with
// Connect's end-of-stream error.
func (srv *Server) toolsConnect(st *streamState, chunk []byte, eos bool) []*extprocv3.ProcessingResponse {
	e := st.enf
	var out []byte
	envs, over := e.connect.feed(chunk)
	if over {
		srv.undecodable(st, "connect: envelope over the cap")
		e.mode = respPass
		out = append(append(out, e.tools.Flush()...), e.connect.rest()...)
		return []*extprocv3.ProcessingResponse{bodyResponse(false, out, eos)}
	}
	for i, env := range envs {
		if env.flags&1 != 0 {
			srv.undecodable(st, "connect: compressed envelope")
			e.mode = respPass
			out = append(out, e.tools.Flush()...)
			for _, rest := range envs[i:] {
				out = append(out, rest.raw...)
			}
			out = append(out, e.connect.rest()...)
			return []*extprocv3.ProcessingResponse{bodyResponse(false, out, eos)}
		}
		out = append(out, e.tools.Feed(env.name(), env.data, env.raw)...)
		if e.tools.Ended() {
			e.ended = true
			if d := e.toolDeny; d != nil {
				dn := srv.denial(st, *d)
				st.denyReason = "denied by interceptor: " + dn.message()
				out = append(out, dn.connectEnd()...)
			}
			return []*extprocv3.ProcessingResponse{bodyResponse(false, out, true)}
		}
	}
	if !eos && !e.waiting() {
		out = append(out, e.tools.Pump()...)
	}
	if eos {
		out = append(append(out, e.tools.Flush()...), e.connect.rest()...)
	}
	return []*extprocv3.ProcessingResponse{bodyResponse(false, out, eos)}
}

// newTimeline follows a StreamTimeline's reply with the stream's deciders.
func newTimeline(dec convo.Deciders) *convo.Stream {
	return convo.NewStream(convo.FormatClaudeAITimeline, convo.ConnectFrame, dec)
}
