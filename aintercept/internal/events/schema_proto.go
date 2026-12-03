package events

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pbwire"
)

// ── Protobuf and framed bodies ───────────────────────────────────────────────
//
// gRPC and Connect carry protobuf, which has no schema on the wire. A body is
// walked without one (package pbwire, the walker claude.ai's Connect-RPC
// reader and the capture anonymizer use) into a field tree: field numbers and
// wire types, never a value.
//
//   - varint, fixed32, fixed64: the wire type.
//   - length-delimited: printable UTF-8 text is "string(<bucket>)" (checked,
//     never kept); anything else that parses whole as a message is one,
//     walked (bounded by depth); the rest is "bytes(<bucket>)". Text first,
//     as the anonymizer does: a short string often happens to parse as a
//     message ("en-US" is one), while a message whose every byte is
//     printable is rare. "empty" is a zero-length value (an empty string,
//     bytes or message: the wire doesn't say).
//   - a field seen more than once is {"repeated": [its distinct shapes]}.
//
// Framings, by content-type: gRPC (application/grpc, +proto, +json) and
// Connect streaming (application/connect+proto, +json) frame each message
// in a 5-byte envelope, a compressed one by the stream's grpc-encoding or
// connect-content-encoding; Connect's last envelope is its end-of-stream
// JSON. Connect unary and plain protobuf (application/proto,
// application/x-protobuf) is one bare message, compressed (if at all) by
// content-encoding like any body.

// bodyFormat is what a body's headers say about how to read it.
type bodyFormat struct {
	contentType string // this half's content-type
	// peerType is the other half's: a Connect stream's reply can be labelled
	// otherwise (claude.ai's StreamTimeline says text/event-stream).
	peerType string
	// msgEncoding is the per-message compression of an enveloped body
	// (grpc-encoding, connect-content-encoding).
	msgEncoding string
}

// Framings.
const (
	framingGRPC    = "grpc"
	framingConnect = "connect"
)

// framingOf is a content-type's framing ("grpc", "connect" or "" for a bare
// message), and the codec its messages are in ("proto" or "json"); ok is
// false for a content-type that isn't one of these.
func framingOf(contentType string) (framing, codec string, ok bool) {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch ct {
	case "application/grpc", "application/grpc+proto":
		return framingGRPC, "proto", true
	case "application/grpc+json":
		return framingGRPC, "json", true
	case "application/connect+proto":
		return framingConnect, "proto", true
	case "application/connect+json":
		return framingConnect, "json", true
	case "application/proto", "application/x-protobuf", "application/protobuf", "application/vnd.google.protobuf":
		return "", "proto", true
	}
	return "", "", false
}

// maxStreamMessages bounds the envelopes of one body that are walked; the
// rest only mark the shape truncated. Each costs at most its own bytes.
const maxStreamMessages = 4096

// shapeFramed fills bs from an enveloped body: each message's shape under
// "message" (Connect's end-of-stream under "end"), distinct ones kept.
// ok is false when the body doesn't start with a whole envelope.
func shapeFramed(bs *BodyShape, raw []byte, framing, codec, msgEncoding string) bool {
	vs := newVariants()
	rest, n := raw, 0
	for len(rest) > 0 && n < maxStreamMessages {
		env, next, ok := pbwire.Next(rest)
		if !ok {
			break
		}
		rest, n = next, n+1
		data := env.Data
		if env.Flags&pbwire.FlagCompressed != 0 {
			d, err := decodeMessage(data, msgEncoding)
			if err != nil {
				vs.add("message", fmt.Sprintf("compressed(%s)", lenBucket(len(data))), 1)
				continue
			}
			data = d
		}
		if framing == framingConnect && env.Flags&pbwire.FlagEndStream != 0 {
			vs.addJSON("end", data)
			continue
		}
		if codec == "json" {
			vs.addJSON("message", data)
			continue
		}
		nodes := 0
		vs.add("message", protoSkeleton(data, 0, &nodes), nodes)
	}
	if n == 0 {
		return false
	}
	bs.Framing = framing
	bs.Kind = "protobuf"
	if codec == "json" {
		bs.Kind = "json"
	}
	bs.Messages = vs.out()
	bs.Truncated = vs.truncated || len(rest) > 0
	return true
}

// decodeMessage decompresses one envelope's message: by the stream's
// declared encoding when it's one decodeBody knows, else as gzip (the one
// both protocols name first, and what an anonymized capture's header hides).
func decodeMessage(b []byte, encoding string) ([]byte, error) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" || enc == "identity" || !decodable(enc) {
		enc = "gzip"
	}
	return decodeBody(b, enc)
}

// shapeProto fills bs from one bare message; ok is false when it isn't one.
func shapeProto(bs *BodyShape, raw []byte) bool {
	if !pbwire.IsMessage(raw) {
		return false
	}
	n := 0
	sk, err := json.Marshal(protoSkeleton(raw, 0, &n))
	if err != nil {
		return false
	}
	bs.Kind, bs.Skeleton, bs.Truncated = "protobuf", sk, n >= maxFingerprintNodes
	return true
}

// protoSkeleton is a message's field tree (see the section comment). n
// counts the nodes visited against maxFingerprintNodes; past it, or past
// maxFingerprintDepth, a value is "…truncated…" and nothing more is read.
func protoSkeleton(b []byte, depth int, n *int) any {
	*n++
	if *n >= maxFingerprintNodes || depth >= maxFingerprintDepth {
		return "…truncated…"
	}
	fs, err := pbwire.Fields(b)
	if err != nil {
		return fmt.Sprintf("bytes(%s)", lenBucket(len(b)))
	}
	byNum := map[int][]any{}
	var order []int
	for _, f := range fs {
		if _, seen := byNum[f.Num]; !seen {
			order = append(order, f.Num)
		}
		byNum[f.Num] = append(byNum[f.Num], protoValue(f, depth+1, n))
		if *n >= maxFingerprintNodes {
			break
		}
	}
	out := make(map[string]any, len(order))
	for _, num := range order {
		vals := byNum[num]
		if len(vals) == 1 {
			out[strconv.Itoa(num)] = vals[0]
			continue
		}
		// Repeated: its distinct shapes, as a JSON array's elements are.
		var shapes []any
		seen := map[string]bool{}
		for _, v := range vals {
			k, _ := json.Marshal(v)
			if seen[string(k)] {
				continue
			}
			seen[string(k)] = true
			if shapes = append(shapes, v); len(shapes) >= 5 {
				break
			}
		}
		out[strconv.Itoa(num)] = map[string]any{"repeated": shapes}
	}
	return out
}

// protoValue is one field's value as a type (or, a message, its tree).
func protoValue(f pbwire.Field, depth int, n *int) any {
	switch f.Type {
	case pbwire.Varint:
		return "varint"
	case pbwire.I32:
		return "fixed32"
	case pbwire.I64:
		return "fixed64"
	}
	switch v := f.Val; {
	case len(v) == 0:
		return "empty"
	case isPrintable(v):
		return fmt.Sprintf("string(%s)", lenBucket(len(v)))
	case pbwire.IsMessage(v):
		return protoSkeleton(v, depth, n)
	default:
		return fmt.Sprintf("bytes(%s)", lenBucket(len(v)))
	}
}

// isPrintable reports whether b is UTF-8 text: printable runes, and line
// breaks and tabs.
func isPrintable(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if !unicode.IsPrint(r) && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return true
}
