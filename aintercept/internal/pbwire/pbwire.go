// Package pbwire reads protobuf on the wire without a schema, and the
// 5-byte envelopes gRPC and Connect frame messages in. It's shared by
// what reads claude.ai's Connect-RPC (convo), what anonymizes it
// (capture) and the schema sampler's field tree (events).
//
// A message is a run of fields, each a tag (field number and wire type) and
// a value. Which length-delimited values are messages and which are strings
// isn't on the wire: callers decide.
package pbwire

import (
	"encoding/binary"
	"errors"
)

// Wire types.
const (
	Varint = 0
	I64    = 1
	Len    = 2
	I32    = 5
)

// MaxField is the highest field number protobuf allows.
const MaxField = 1<<29 - 1

// ErrNotMessage is a byte string that isn't a well-formed message.
var ErrNotMessage = errors.New("not a protobuf message")

// Field is one field: its number, wire type and value (a length-delimited
// field's content, a varint's or a fixed value's bytes as encoded), and
// the whole field as it was (tag, length and value).
type Field struct {
	Num, Type int
	Val, Raw  []byte
}

// uvarint reads a varint at b[i:].
func uvarint(b []byte, i int) (uint64, int, error) {
	v, n := binary.Uvarint(b[i:])
	if n <= 0 {
		return 0, 0, ErrNotMessage
	}
	return v, i + n, nil
}

// Fields splits a message into its fields, failing on anything that isn't a
// well-formed message: every tag valid, every value whole, and the bytes
// consumed exactly. It never allocates more than the fields it returns.
func Fields(b []byte) ([]Field, error) {
	var out []Field
	for i := 0; i < len(b); {
		tag, j, err := uvarint(b, i)
		if err != nil {
			return nil, err
		}
		num, typ := tag>>3, int(tag&7)
		if num == 0 || num > MaxField {
			return nil, ErrNotMessage
		}
		var end int
		switch typ {
		case Varint:
			if _, end, err = uvarint(b, j); err != nil {
				return nil, err
			}
		case I64:
			end = j + 8
		case I32:
			end = j + 4
		case Len:
			n, k, err := uvarint(b, j)
			if err != nil || n > uint64(len(b)-k) {
				return nil, ErrNotMessage
			}
			j, end = k, k+int(n)
		default:
			return nil, ErrNotMessage
		}
		if end > len(b) {
			return nil, ErrNotMessage
		}
		out = append(out, Field{Num: int(num), Type: typ, Val: b[j:end], Raw: b[i:end]})
		i = end
	}
	return out, nil
}

// IsMessage reports whether b is a non-empty, well-formed message.
func IsMessage(b []byte) bool {
	_, err := Fields(b)
	return len(b) > 0 && err == nil
}

// Append appends one field.
func Append(out []byte, num, typ int, val []byte) []byte {
	out = binary.AppendUvarint(out, uint64(num)<<3|uint64(typ))
	if typ == Len {
		out = binary.AppendUvarint(out, uint64(len(val)))
	}
	return append(out, val...)
}

// Envelope flags. gRPC and Connect frame each message as a flags byte and a
// big-endian 4-byte length; bit 0 is "compressed" in both. Connect's bit 1
// is the end of a stream (its message JSON); gRPC-Web's bit 7 is trailers.
const (
	FlagCompressed = 0x01
	FlagEndStream  = 0x02
)

// Envelope is one framed message: its flags and its bytes as sent (still
// compressed when the flag says so).
type Envelope struct {
	Flags byte
	Data  []byte
}

// Next reads the envelope at the start of body; ok is false when body
// doesn't start with a whole one. It never copies: Data is a slice of body.
func Next(body []byte) (env Envelope, rest []byte, ok bool) {
	if len(body) < 5 {
		return Envelope{}, body, false
	}
	n := binary.BigEndian.Uint32(body[1:5])
	if uint64(n) > uint64(len(body)-5) {
		return Envelope{}, body, false
	}
	return Envelope{Flags: body[0], Data: body[5 : 5+int(n)]}, body[5+int(n):], true
}

// Envelopes splits a whole body into its envelopes, at most max of them (0:
// no limit). rest is what's left: a cut envelope, or the envelopes past max.
func Envelopes(body []byte, max int) (envs []Envelope, rest []byte) {
	for max == 0 || len(envs) < max {
		env, next, ok := Next(body)
		if !ok {
			break
		}
		envs, body = append(envs, env), next
	}
	return envs, body
}
