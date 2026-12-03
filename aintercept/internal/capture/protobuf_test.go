package capture

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func pbmsg(kv ...any) []byte {
	var out []byte
	for i := 0; i < len(kv); i += 2 {
		num := kv[i].(int)
		switch v := kv[i+1].(type) {
		case int:
			out = binary.AppendUvarint(out, uint64(num)<<3)
			out = binary.AppendUvarint(out, uint64(v))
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

func pbget(b []byte, path ...int) []byte {
	for _, num := range path {
		fs, err := pbParse(b)
		if err != nil {
			return nil
		}
		var next []byte
		for _, f := range fs {
			if f.Num == num {
				next = f.Val
				break
			}
		}
		b = next
	}
	return b
}

// A send, anonymized without a schema: the prompt and ids replaced, the
// structure (and the model, a kind) kept, every length re-encoded.
func TestProtoAnonymizes(t *testing.T) {
	prompt := "Ask Jane Doe about the Paris café — she knows"
	uuid := "4b6f1a2e-9c3d-4e5f-8a7b-1c2d3e4f5a6b"
	body := pbmsg(1, pbmsg(2, uuid, 14, "en-US"),
		2, pbmsg(1, uuid, 3, prompt, 57, pbmsg(2, "claude-opus-5-5"), 15, pbmsg(2, 9, 3, "txt", 4, "secret notes"), 18, 2),
		9, []byte{0xff, 0xfe, 0x01})
	a := NewAnonymizer()
	a.models["claude-opus-5-5"] = true
	out, err := a.Proto(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, real := range []string{"Jane", "Paris", "secret", uuid} {
		if bytes.Contains(out, []byte(real)) {
			t.Fatalf("%q survived", real)
		}
	}
	if got := string(pbget(out, 2, 3)); len(got) != len(prompt) || strings.ContainsAny(got, "JPs") {
		t.Fatalf("prompt %q", got)
	}
	if string(pbget(out, 2, 57, 2)) != "claude-opus-5-5" || string(pbget(out, 2, 15, 3)) != "txt" {
		t.Fatal("structure wasn't kept")
	}
	if string(pbget(out, 1, 2)) != string(pbget(out, 2, 1)) {
		t.Fatal("the same id became two fakes")
	}
	if !bytes.Equal(pbget(out, 9), []byte{0, 0, 0}) {
		t.Fatalf("bytes %x", pbget(out, 9))
	}
	if _, err := pbParse(out); err != nil {
		t.Fatal(err)
	}
}

// A Connect stream: envelopes kept, a compressed one compressed again, the
// end-of-stream message anonymized as JSON.
func TestConnectAnonymizes(t *testing.T) {
	env := func(flags byte, msg []byte) []byte {
		h := []byte{flags, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(h[1:], uint32(len(msg)))
		return append(h, msg...)
	}
	body := append(env(0, pbmsg(1, pbmsg(2, pbmsg(1, "cblk_01", 2, "Jane said hi")))), env(2, []byte(`{"error":{"code":"not_found","message":"Jane's chat is gone"}}`))...)
	out, err := NewAnonymizer().Connect(body)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("Jane")) || !bytes.Contains(out, []byte(`"code":"not_found"`)) || out[0] != 0 {
		t.Fatalf("connect %q", out)
	}
}

// gRPC's and Connect's encoding headers are protocol, not identity: kept, so
// a replayed stream's compressed messages are read by what it declared.
func TestEncodingHeadersKept(t *testing.T) {
	a := NewAnonymizer()
	h := map[string]string{"connect-accept-encoding": "gzip", "grpc-accept-encoding": "gzip,identity",
		"connect-content-encoding": "gzip", "grpc-encoding": "gzip"}
	req, err := a.Headers(h)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.ResponseHeaders(h)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		if req[k] != v || resp[k] != v {
			t.Errorf("%s: request %q, response %q; want %q", k, req[k], resp[k], v)
		}
	}
}
