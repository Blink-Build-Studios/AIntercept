package main

// A fake claude.ai for the Interceptor's end-to-end test: its Connect-RPC
// (PerformAction, StreamTimeline) and its REST completion. Synthetic content
// only, in the real field layout (docs/INTERCEPTOR.md, "claude.ai"), or a
// corpus case's anonymized response replayed (FIXTURE_CAPTURES).
//
//   - PerformAction answers {6: now, ms}, echoing the request body in
//     X-Fixture-Received (as /v1/messages does).
//   - StreamTimeline answers with Connect envelopes labelled
//     text/event-stream, as claude.ai labels some: the case named by
//     x-fixture-case (its response-body.bin), or a turn made from
//     x-fixture-text (pieces, "|"-separated: the first in the block's first
//     full copy, the rest as deltas, a full copy ahead of the deltas midway,
//     and a final one) and x-fixture-tool (a finished tool block whose input
//     says it). Envelopes go compressed only when the request accepts gzip
//     (connect-accept-encoding), as the protocol has it.
//   - The REST completion is /v1/messages' echo.

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func claudeAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/claudeai-rpc/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Fixture-Received", base64.StdEncoding.EncodeToString(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/StreamTimeline"):
			timeline(w, r)
		default:
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(pbInt(nil, 6, uint64(time.Now().UnixMilli())))
		}
	})
	mux.HandleFunc("/api/organizations/", messages) // the REST completion
}

// pbLen appends a length-delimited field (a string or a message).
func pbLen(out []byte, num int, val []byte) []byte {
	out = binary.AppendUvarint(out, uint64(num)<<3|2)
	out = binary.AppendUvarint(out, uint64(len(val)))
	return append(out, val...)
}

// pbInt appends a varint field.
func pbInt(out []byte, num int, v uint64) []byte {
	out = binary.AppendUvarint(out, uint64(num)<<3)
	return binary.AppendUvarint(out, v)
}

func envelope(flags byte, msg []byte) []byte {
	h := []byte{flags, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[1:], uint32(len(msg)))
	return append(h, msg...)
}

const (
	claudeReply = "22222222-2222-4222-8222-222222222222"
	claudeGroup = "dgrp_fixture"
	claudeText  = "cblk_fixture_text"
	claudeTool  = "cblk_fixture_tool"
)

// update is a frame: {1: {10: cursor, 11: 1, <kind>}}.
func update(kind int, val []byte) []byte {
	u := pbLen(nil, 10, pbLen(nil, 1, []byte("cursor")))
	u = pbInt(u, 11, 1)
	return pbLen(nil, 1, pbLen(u, kind, val))
}

func textBlock(text string, done bool) []byte {
	b := pbLen(nil, 1, []byte(claudeText))
	b = pbLen(b, 2, []byte(claudeGroup))
	if done {
		b = pbInt(b, 4, 1)
	}
	b = pbLen(b, 9, []byte(text))
	return pbLen(nil, 5, pbLen(b, 10, pbInt(nil, 1, 2)))
}

func timeline(w http.ResponseWriter, r *http.Request) {
	gz := strings.Contains(r.Header.Get("Connect-Accept-Encoding"), "gzip")
	w.Header().Set("Content-Type", "text/event-stream") // as claude.ai labels some
	if gz {
		w.Header().Set("Connect-Content-Encoding", "gzip")
	}
	f, _ := w.(http.Flusher)
	send := func(b []byte) {
		_, _ = w.Write(b)
		if f != nil {
			f.Flush()
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := r.Header.Get("X-Fixture-Case"); c != "" {
		b, err := os.ReadFile(filepath.Join(os.Getenv("FIXTURE_CAPTURES"), filepath.Clean("/"+c), "response-body.bin"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		for i := 0; i+5 <= len(b); {
			n := int(binary.BigEndian.Uint32(b[i+1:]))
			env := b[i : i+5+n]
			i += 5 + n
			if env[0]&1 != 0 && !gz { // the client accepts none: send it plain
				zr, err := gzip.NewReader(bytes.NewReader(env[5:]))
				if err != nil {
					continue
				}
				msg, _ := io.ReadAll(zr)
				env = envelope(env[0]&^1, msg)
			}
			send(env)
		}
		return
	}
	msg := pbLen(nil, 1, []byte(claudeReply))
	msg = pbInt(msg, 3, 2) // the assistant's
	ents := pbLen(nil, 3, msg)
	ents = pbLen(ents, 4, pbLen(pbLen(nil, 1, []byte(claudeGroup)), 2, []byte(claudeReply)))
	pieces := strings.Split(r.Header.Get("X-Fixture-Text"), "|")
	ents = append(ents, textBlock(pieces[0], false)...)
	send(envelope(0, update(1, ents)))
	all := pieces[0]
	for i, p := range pieces[1:] {
		all += p
		if i == len(pieces[1:])/2 { // a full copy, ahead of the deltas
			send(envelope(0, update(1, textBlock(all, false))))
			continue
		}
		send(envelope(0, update(2, pbLen(pbLen(nil, 1, []byte(claudeText)), 2, []byte(p)))))
	}
	send(envelope(0, update(1, textBlock(all, true))))
	if args := r.Header.Get("X-Fixture-Tool"); args != "" {
		b := pbLen(nil, 1, []byte(claudeTool))
		b = pbLen(b, 2, []byte(claudeGroup))
		b = pbInt(b, 4, 1)
		b = pbInt(b, 8, 2)
		b = pbLen(b, 10, pbInt(nil, 1, 3))
		b = pbLen(b, 25, pbLen(nil, 28, pbLen(nil, 1, pbLen(pbLen(nil, 1, []byte("query")), 2, []byte(args)))))
		b = pbLen(b, 40, []byte("web_search"))
		b = pbLen(b, 41, []byte("toolu_fixture"))
		send(envelope(0, update(1, pbLen(nil, 5, b))))
	}
	send(envelope(0, pbLen(nil, 1, pbLen(nil, 6, pbInt(nil, 1, 8))))) // a heartbeat
	send(envelope(2, []byte(`{"metadata":{"Stream-Close-Reason":["done"]}}`)))
}
