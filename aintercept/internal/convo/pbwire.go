package convo

import (
	"encoding/binary"
	"errors"
)

// Protobuf on the wire, without a schema (claude.ai's Connect-RPC API has
// none we can use): a message is a run of fields, each a tag (field number
// and wire type) and a value. Reading takes a field's value by number;
// rewriting re-encodes a changed value's length and, through pbMap's nesting,
// the length of every message that holds it. Every other byte is as it was.
//
// Which values are messages and which are strings isn't on the wire: the
// callers name the paths they read (claudeai.go), and never guess.

// Wire types.
const (
	pbVarint = 0
	pbI64    = 1
	pbLen    = 2
	pbI32    = 5
)

var errPB = errors.New("not a protobuf message")

// pbField is one field: its number, wire type and value (a length-delimited
// field's content, a varint's or a fixed value's bytes as encoded).
type pbField struct {
	num, typ int
	val      []byte
	raw      []byte // the whole field as it was: tag, length and value
}

// uvarint reads a varint at b[i:].
func uvarint(b []byte, i int) (uint64, int, error) {
	v, n := binary.Uvarint(b[i:])
	if n <= 0 {
		return 0, 0, errPB
	}
	return v, i + n, nil
}

// pbFields splits a message into its fields, failing on anything that isn't
// a well-formed message.
func pbFields(b []byte) ([]pbField, error) {
	var out []pbField
	for i := 0; i < len(b); {
		tag, j, err := uvarint(b, i)
		if err != nil {
			return nil, err
		}
		num, typ := int(tag>>3), int(tag&7)
		if num == 0 || num > 1<<29-1 {
			return nil, errPB
		}
		var end int
		switch typ {
		case pbVarint:
			if _, end, err = uvarint(b, j); err != nil {
				return nil, err
			}
		case pbI64:
			end = j + 8
		case pbI32:
			end = j + 4
		case pbLen:
			n, k, err := uvarint(b, j)
			if err != nil || n > uint64(len(b)-k) {
				return nil, errPB
			}
			j, end = k, k+int(n)
		default:
			return nil, errPB
		}
		if end > len(b) {
			return nil, errPB
		}
		out = append(out, pbField{num: num, typ: typ, val: b[j:end], raw: b[i:end]})
		i = end
	}
	return out, nil
}

// pbAll is the values of every field num of b (length-delimited ones' content).
func pbAll(b []byte, num int) [][]byte {
	fs, err := pbFields(b)
	if err != nil {
		return nil
	}
	var out [][]byte
	for _, f := range fs {
		if f.num == num {
			out = append(out, f.val)
		}
	}
	return out
}

// pbGet is the first field num's value along a path of field numbers.
func pbGet(b []byte, path ...int) ([]byte, bool) {
	for _, num := range path {
		vs := pbAll(b, num)
		if len(vs) == 0 {
			return nil, false
		}
		b = vs[0]
	}
	return b, true
}

// pbString is the string at path ("" when it's absent).
func pbString(b []byte, path ...int) string {
	v, _ := pbGet(b, path...)
	return string(v)
}

// pbUint is the varint at path.
func pbUint(b []byte, path ...int) (uint64, bool) {
	v, ok := pbGet(b, path...)
	if !ok {
		return 0, false
	}
	n, _, err := uvarint(v, 0)
	return n, err == nil
}

// pbHas reports whether b has a field num.
func pbHas(b []byte, num int) bool { return len(pbAll(b, num)) > 0 }

// pbAppend appends one field.
func pbAppend(out []byte, num, typ int, val []byte) []byte {
	out = binary.AppendUvarint(out, uint64(num)<<3|uint64(typ))
	if typ == pbLen {
		out = binary.AppendUvarint(out, uint64(len(val)))
	}
	return append(out, val...)
}

// pbEncodeVarint is a varint value's bytes, as a pbField holds them.
func pbEncodeVarint(v uint64) []byte { return binary.AppendUvarint(nil, v) }

// pbMap rewrites b field by field: f gets each field (its index among the
// fields with its number, from 0) and returns its value, changed or not, and
// whether to keep it. Lengths are re-encoded; nothing else changes.
func pbMap(b []byte, f func(num, typ, nth int, val []byte) ([]byte, bool, error)) ([]byte, error) {
	fs, err := pbFields(b)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(b))
	seen := map[int]int{}
	for _, fl := range fs {
		nth := seen[fl.num]
		seen[fl.num]++
		val, keep, err := f(fl.num, fl.typ, nth, fl.val)
		if err != nil {
			return nil, err
		}
		switch {
		case !keep:
		case len(val) == len(fl.val) && (len(val) == 0 || &val[0] == &fl.val[0]):
			out = append(out, fl.raw...) // unchanged: its bytes as they were
		default:
			out = pbAppend(out, fl.num, fl.typ, val)
		}
	}
	return out, nil
}

// pbStep is one step of a path to a value: field num, its nth occurrence.
type pbStep struct{ num, nth int }

// pbSet is b with the value at path replaced by val.
func pbSet(b []byte, path []pbStep, val []byte) ([]byte, error) {
	if len(path) == 0 {
		return val, nil
	}
	found := false
	out, err := pbMap(b, func(num, typ, nth int, v []byte) ([]byte, bool, error) {
		if num != path[0].num || nth != path[0].nth {
			return v, true, nil
		}
		found = true
		nv, err := pbSet(v, path[1:], val)
		return nv, true, err
	})
	if err == nil && !found {
		err = errors.New("no value at the path")
	}
	return out, err
}
