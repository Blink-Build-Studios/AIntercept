package events

import (
	"encoding/json"
	"strconv"
)

// ── A cut JSON body ──────────────────────────────────────────────────────────
//
// A body past the observer's buffer (512 KiB for a response, 4 MiB for a
// request) is cut mid-value, so it doesn't parse. prefixJSON reads the
// prefix as far as it goes: every object key and value type up to the cut,
// the containers open at the cut closed, a member whose key or value the
// cut split dropped. It's the decoder skeleton() reads, so a string is only
// its length (strLen): its content is never copied.
//
// Only a cut is forgiven. A syntax error before the end of the input (a
// malformed body, or bytes after a whole value) fails, and the body stays
// text. Past maxFingerprintNodes values, reading stops: the skeleton is
// capped there anyway, and the body is marked truncated either way.

// strLen is a JSON string's length, in place of its content.
type strLen int

// prefixJSON decodes b's JSON prefix. cut is true when the input ended
// inside a value; ok is false on a syntax error.
func prefixJSON(b []byte, nodes *int) (v any, cut, ok bool) {
	p := &prefixParser{b: b, nodes: nodes}
	v, err := p.value(0)
	switch err {
	case errCut, errFull:
		return v, true, v != nil
	case nil:
		p.space()
		return v, false, p.i == len(p.b)
	}
	return nil, false, false
}

type prefixParser struct {
	b     []byte
	i     int
	nodes *int
}

type prefixErr string

func (e prefixErr) Error() string { return string(e) }

const (
	errCut    = prefixErr("cut")    // the input ended inside a value
	errSyntax = prefixErr("syntax") // not JSON
	errFull   = prefixErr("full")   // past the node cap: stop reading
)

// maxPrefixDepth bounds nesting (the stack); deeper is a syntax error.
const maxPrefixDepth = 512

func (p *prefixParser) space() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
		default:
			return
		}
	}
}

// value reads one value. On errCut or errFull it returns what it read so far
// (nil when nothing of it is usable).
func (p *prefixParser) value(depth int) (any, error) {
	if depth > maxPrefixDepth {
		return nil, errSyntax
	}
	if *p.nodes++; *p.nodes > maxFingerprintNodes {
		return nil, errFull
	}
	p.space()
	if p.i >= len(p.b) {
		return nil, errCut
	}
	switch c := p.b[p.i]; {
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case c == '"':
		n, err := p.str()
		if err != nil {
			return nil, err
		}
		return strLen(n), nil
	case c == 't':
		return p.literal("true", true)
	case c == 'f':
		return p.literal("false", false)
	case c == 'n':
		return p.literal("null", nil)
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	}
	return nil, errSyntax
}

func (p *prefixParser) object(depth int) (any, error) {
	p.i++ // {
	out := map[string]any{}
	for first := true; ; first = false {
		p.space()
		if p.i >= len(p.b) {
			return out, errCut
		}
		if p.b[p.i] == '}' {
			p.i++
			return out, nil
		}
		if !first {
			if p.b[p.i] != ',' {
				return nil, errSyntax
			}
			p.i++
			p.space()
			if p.i >= len(p.b) {
				return out, errCut
			}
		}
		if p.b[p.i] != '"' {
			return nil, errSyntax
		}
		start := p.i
		if _, err := p.str(); err != nil {
			if err == errCut {
				return out, errCut // a cut key: the member is dropped
			}
			return nil, err
		}
		var key string
		if json.Unmarshal(p.b[start:p.i], &key) != nil {
			return nil, errSyntax
		}
		p.space()
		if p.i >= len(p.b) {
			return out, errCut
		}
		if p.b[p.i] != ':' {
			return nil, errSyntax
		}
		p.i++
		v, err := p.value(depth + 1)
		if err != nil {
			if err == errSyntax {
				return nil, err
			}
			if v != nil {
				out[key] = v
			}
			return out, err
		}
		out[key] = v
	}
}

func (p *prefixParser) array(depth int) (any, error) {
	p.i++ // [
	out := []any{}
	for first := true; ; first = false {
		p.space()
		if p.i >= len(p.b) {
			return out, errCut
		}
		if p.b[p.i] == ']' {
			p.i++
			return out, nil
		}
		if !first {
			if p.b[p.i] != ',' {
				return nil, errSyntax
			}
			p.i++
		}
		v, err := p.value(depth + 1)
		if err != nil {
			if err == errSyntax {
				return nil, err
			}
			if v != nil {
				out = append(out, v)
			}
			return out, err
		}
		out = append(out, v)
	}
}

// str reads a string at p.i and returns its length (escaped, as on the
// wire, which is what the bucket needs). A cut string is errCut.
func (p *prefixParser) str() (int, error) {
	start := p.i
	p.i++ // "
	for p.i < len(p.b) {
		switch c := p.b[p.i]; {
		case c == '\\':
			p.i += 2
		case c == '"':
			p.i++
			return p.i - start - 2, nil
		case c < 0x20:
			return 0, errSyntax
		default:
			p.i++
		}
	}
	p.i = len(p.b)
	return 0, errCut
}

func (p *prefixParser) literal(word string, v any) (any, error) {
	for k := 0; k < len(word); k++ {
		if p.i+k >= len(p.b) {
			p.i = len(p.b)
			return nil, errCut
		}
		if p.b[p.i+k] != word[k] {
			return nil, errSyntax
		}
	}
	p.i += len(word)
	return v, nil
}

// number reads a number. One the cut ends is still a number: its type is
// what the skeleton keeps, and digits cut short don't change int to float
// unless the cut fell before a fraction.
func (p *prefixParser) number() (any, error) {
	start := p.i
digits:
	for p.i < len(p.b) {
		switch c := p.b[p.i]; {
		case c >= '0' && c <= '9', c == '-', c == '+', c == '.', c == 'e', c == 'E':
			p.i++
		default:
			break digits
		}
	}
	lit := string(p.b[start:p.i])
	f, err := strconv.ParseFloat(lit, 64)
	if p.i >= len(p.b) {
		if err != nil {
			return nil, errCut // "-", "1e": nothing usable
		}
		return f, errCut
	}
	if err != nil {
		return nil, errSyntax
	}
	return f, nil
}
