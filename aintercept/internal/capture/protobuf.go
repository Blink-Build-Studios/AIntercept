package capture

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pbwire"
)

// Protobuf without a schema (claude.ai's Connect-RPC): a body is walked field
// by field and rebuilt, every length re-encoded (a replacement can change a
// string's byte length). What's on the wire doesn't say which values are
// messages, so:
//
//   - a value that is printable UTF-8 text is a string (text that happens to
//     parse as a message, "en-US" say, is still text): replaced as any value
//     is (Default: ids by fakes of their shape, text by placeholder text),
//     except at the paths in protoPaths, whose values are structure (a
//     model, a kind, a built-in tool) or need a treatment of their own;
//   - any other value that parses whole as a message is one, and is walked
//     (its tags and lengths aren't text);
//   - anything else is bytes (a hash, a signature): zeros of its length.
//
// Numbers are kept. When it can't tell, it replaces.

// protoTreatment is what a string at a known path is.
type protoTreatment int

const (
	protoKeep  protoTreatment = iota + 1 // structure: kept when it reads as one token
	protoModel                           // a model's name
	protoTool                            // a tool's name: built-ins kept, any other a placeholder
	protoJSON                            // JSON text (a tool's input)
)

// protoPaths are the paths (field numbers from the body's root, dot-joined)
// whose strings aren't replaced as text: PerformAction's, PrepareSend's and
// the timeline's (docs/INTERCEPTOR.md, "claude.ai").
var protoPaths = map[string]protoTreatment{
	// PerformAction: the send's model, an inline attachment's kind, the
	// events a context acknowledges, a control response's keys.
	"2.57.2": protoModel, "2.7.2": protoModel, "15.1.57.2": protoModel, "15.1.7.2": protoModel,
	"2.15.3": protoKeep, "1.17.1.1.2": protoKeep, "4.2.1.1": protoKeep,
	"2.16.7": protoTool, "15.1.16.7": protoTool,
	// PrepareSend's response: its metadata's keys.
	"4.1": protoKeep,
	// PerformAction's response: the event it made.
	"2.2.2": protoKeep,
	// The timeline: the conversation's model and settings, a sign request's
	// events, block and control request tools and inputs, usage limits.
	"1.1.2.6.2": protoModel, "1.1.2.10.16": protoKeep, "1.1.2.10.17": protoKeep, "1.1.2.8.2.7.2": protoKeep,
	"1.1.5.40": protoTool, "1.1.5.25.28.1.1": protoKeep, "1.1.5.13.28.1.1": protoKeep,
	"1.1.7.3.13.1": protoTool, "1.1.7.3.13.3": protoTool, "1.1.7.3.13.2": protoJSON, "1.1.7.3.13.4": protoJSON,
	"1.1.7.3.4.1": protoKeep, "1.1.7.4.1.1": protoKeep,
	"1.4.6": protoKeep, "1.4.9": protoKeep,
}

// builtinTools are claude.ai's own tools, kept by name; any other (a
// connector's, a desktop extension's) names a company's systems.
var builtinTools = set("web_search", "web_fetch", "memory_read", "memory_write", "memory_user_edits", "memory_str_replace",
	"tool_search", "conversation_search", "recent_chats", "recipe_display_v0", "chart_display_v0", "message_compose_v1",
	"propose_skills", "bash_tool", "view", "create_file", "str_replace", "present_files", "AskUserQuestion", "other",
	"launch_extended_search_task")

// structural is a value that reads as one token of structure (a kind, a
// key, an enum): lowercase or uppercase words, at most two digits.
func structural(s string) bool {
	if s == "" || len(s) > 48 || strings.ToLower(s) != s && strings.ToUpper(s) != s {
		return false
	}
	digits := 0
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '-', c == '.':
		default:
			return false
		}
	}
	return digits <= 2
}

// pbParse splits a message into its fields (pbwire.Fields).
func pbParse(b []byte) ([]pbwire.Field, error) { return pbwire.Fields(b) }

// isMessage reports whether a value parses whole as a message.
func isMessage(b []byte) bool { return pbwire.IsMessage(b) }

func isText(b []byte) bool {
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

// Proto anonymizes a protobuf message.
func (a *Anonymizer) Proto(b []byte) ([]byte, error) { return a.proto(b, "") }

func (a *Anonymizer) proto(b []byte, path string) ([]byte, error) {
	fs, err := pbParse(b)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, f := range fs {
		p := strconv.Itoa(f.Num)
		if path != "" {
			p = path + "." + p
		}
		val := f.Val
		if f.Type == pbwire.Len {
			switch {
			case isText(val):
				val = []byte(a.protoString(p, string(val)))
			case isMessage(val):
				if val, err = a.proto(val, p); err != nil {
					return nil, err
				}
			default:
				val = make([]byte, len(val))
			}
		}
		out = pbwire.Append(out, f.Num, f.Type, val)
	}
	return out, nil
}

func (a *Anonymizer) protoString(path, s string) string {
	switch protoPaths[path] {
	case protoKeep:
		if structural(s) {
			return s
		}
	case protoModel:
		return a.Default(s)
	case protoTool:
		if builtinTools[s] {
			return s
		}
		if strings.HasPrefix(s, "mcp__") {
			return a.ToolName(s)
		}
		return a.fake("tool:"+s, func(n int) string { return fill(s, n, false) })
	case protoJSON:
		return a.JSONText(s)
	}
	if path == "4.2.1.2" && (s == "always" || s == "once" || s == "deny" || s == "allow") { // a permission decision
		return s
	}
	return a.Default(s)
}

// Connect anonymizes a Connect stream: each envelope's message (a
// compressed one decompressed, anonymized and compressed again), the
// end-of-stream message as JSON.
func (a *Anonymizer) Connect(body []byte) ([]byte, error) {
	envs, rest := pbwire.Envelopes(body, 0)
	if len(rest) > 0 {
		return nil, errors.New("a cut envelope")
	}
	var out []byte
	for _, env := range envs {
		flags, msg := env.Flags, env.Data
		var err error
		if flags&1 != 0 {
			zr, zerr := gzip.NewReader(bytes.NewReader(msg))
			if zerr != nil {
				return nil, zerr
			}
			if msg, err = io.ReadAll(zr); err != nil {
				return nil, err
			}
		}
		switch {
		case flags&2 != 0 && json.Valid(msg):
			msg, err = a.JSON(msg)
		case len(msg) > 0:
			msg, err = a.Proto(msg)
		}
		if err != nil {
			return nil, err
		}
		if flags&1 != 0 {
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			_, _ = zw.Write(msg)
			_ = zw.Close()
			msg = z.Bytes()
		}
		hdr := []byte{flags, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(hdr[1:], uint32(len(msg)))
		out = append(append(out, hdr...), msg...)
	}
	return out, nil
}
