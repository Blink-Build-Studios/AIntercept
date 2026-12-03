package pbwire

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func field(num, typ int, val []byte) []byte { return Append(nil, num, typ, val) }

func TestFields(t *testing.T) {
	inner := field(1, Len, []byte("abc"))
	msg := append(field(1, Varint, binary.AppendUvarint(nil, 300)), field(2, Len, inner)...)
	msg = append(msg, field(3, I32, []byte{1, 2, 3, 4})...)
	msg = append(msg, field(4, I64, make([]byte, 8))...)
	fs, err := Fields(msg)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ num, typ int }{{1, Varint}, {2, Len}, {3, I32}, {4, I64}}
	if len(fs) != len(want) {
		t.Fatalf("got %d fields", len(fs))
	}
	for i, w := range want {
		if fs[i].Num != w.num || fs[i].Type != w.typ {
			t.Errorf("field %d: got %d/%d, want %d/%d", i, fs[i].Num, fs[i].Type, w.num, w.typ)
		}
	}
	if !bytes.Equal(fs[1].Val, inner) || !bytes.Equal(fs[1].Raw, field(2, Len, inner)) {
		t.Errorf("a length-delimited field's value is its content, its raw the whole field")
	}
	if !IsMessage(inner) || IsMessage(nil) {
		t.Error("IsMessage")
	}
}

func TestFieldsRefuses(t *testing.T) {
	for name, b := range map[string][]byte{
		"field 0":        {0x02, 0x00},
		"wire type 3":    {0x0b},
		"cut varint":     {0x08, 0x80},
		"cut length":     {0x0a, 0x05, 'a'},
		"cut fixed32":    {0x0d, 1, 2},
		"cut fixed64":    {0x09, 1, 2, 3},
		"field too high": binary.AppendUvarint(nil, uint64(1<<29)<<3),
	} {
		if _, err := Fields(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestEnvelopes(t *testing.T) {
	env := func(flags byte, msg []byte) []byte {
		h := []byte{flags, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(h[1:], uint32(len(msg)))
		return append(h, msg...)
	}
	body := append(env(0, []byte("a")), env(1, []byte("bc"))...)
	body = append(body, env(2, []byte("{}"))...)
	envs, rest := Envelopes(append(body, 0, 0, 0, 0, 9, 'x'), 0)
	if len(envs) != 3 || envs[1].Flags != 1 || string(envs[1].Data) != "bc" || string(envs[2].Data) != "{}" {
		t.Fatalf("envelopes: %+v", envs)
	}
	if string(rest) != "\x00\x00\x00\x00\x09x" {
		t.Fatalf("an incomplete envelope is the rest: %q", rest)
	}
	if envs, rest := Envelopes(body, 2); len(envs) != 2 || len(rest) != len(env(2, []byte("{}"))) {
		t.Fatalf("max: got %d envelopes, rest %d", len(envs), len(rest))
	}
}

// Random bytes never panic, and what parses re-encodes to the same bytes.
func FuzzFields(f *testing.F) {
	f.Add(field(1, Len, field(2, Varint, []byte{5})))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01})
	f.Fuzz(func(t *testing.T, b []byte) {
		fs, err := Fields(b)
		if err != nil {
			return
		}
		var out []byte
		for _, fl := range fs {
			out = append(out, fl.Raw...)
		}
		if !bytes.Equal(out, b) {
			t.Fatal("the fields' raw bytes are not the message")
		}
		_, _ = Envelopes(b, 0)
	})
}
