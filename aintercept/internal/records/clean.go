package records

import (
	"reflect"
	"strings"
	"sync"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
)

// idColumn is whether a column holds a client-controlled id that canon caps
// (docs/PIPELINE.md §3.1): session, request, call, event and prompt ids.
func idColumn(col string) bool {
	switch col {
	case "call_id", "correlation_id", "batch_id", // call ids (a batch is its request's call)
		"session_id", "batch_session", "batch_other_sessions",
		"prompt_id", "request_id", "client_request_id",
		"event_key", "client_event_id":
		return true
	}
	return false
}

// longText is whether a column is text no index or rollup key holds that runs
// long in real traffic, capped at canon.MaxLongTextBytes rather than
// MaxTextBytes: a call's path and error, a verdict's reason.
func longText(col string) bool { return col == "path" || col == "error" || col == "reason" }

// Clean sanitizes a record in place (canon.CleanID, CapText, CleanJSON and
// the tool and detail cleaners): no string it holds has a NUL, no *_json
// column a NUL escape, no id is over canon.MaxIDBytes (a longer one is
// hashed), no other text over canon.MaxTextBytes (MaxLongTextBytes for the
// longText columns; a longer one is cut), and
// the tool lists, tool uses and detail are held to their caps. Every string
// field is covered, nested ones included, so a field added later is too; the
// same column is cleaned the same way in every record, so rows derived from
// one value still join. Idempotent; clean records are unchanged. The observer
// cleans each record it builds, and a worker each record it reads
// (ReadRawFile), so a raw file written without a cap loads as one with it.
func Clean(r *Record) {
	cleanValue(reflect.ValueOf(r).Elem())
}

// cleaner is how a field's strings are cleaned.
type cleaner func(string) string

type fieldPlan struct {
	index int
	clean cleaner // for a string or []string field
	sub   bool    // a struct, or a pointer to one: cleaned in turn
}

var plans sync.Map // reflect.Type -> []fieldPlan

func planOf(t reflect.Type) []fieldPlan {
	if p, ok := plans.Load(t); ok {
		return p.([]fieldPlan)
	}
	var out []fieldPlan
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		col, _, _ := strings.Cut(f.Tag.Get("parquet"), ",")
		c := canon.CapText
		switch {
		case idColumn(col):
			c = canon.CleanID
		case longText(col):
			c = canon.CapLongText
		case col == "tools_offered":
			c = func(s string) string { return canon.CleanToolList(canon.CleanJSON(s)) }
		case col == "tool_uses_json":
			c = func(s string) string { return canon.CleanToolUses(canon.CleanJSON(s)) }
		case col == "detail_json":
			c = func(s string) string { return canon.CleanDetail(canon.CleanJSON(s)) }
		case strings.HasSuffix(col, "_json"):
			c = canon.CleanJSON
		}
		ft := f.Type
		switch {
		case ft.Kind() == reflect.String, ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.String:
			out = append(out, fieldPlan{index: i, clean: c})
		case ft.Kind() == reflect.Struct, ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct:
			out = append(out, fieldPlan{index: i, sub: true})
		}
	}
	plans.Store(t, out)
	return out
}

func cleanValue(v reflect.Value) {
	for _, p := range planOf(v.Type()) {
		f := v.Field(p.index)
		switch {
		case p.sub && f.Kind() == reflect.Pointer:
			if !f.IsNil() {
				cleanValue(f.Elem())
			}
		case p.sub:
			cleanValue(f)
		case f.Kind() == reflect.String:
			if s, c := f.String(), p.clean(f.String()); c != s {
				f.SetString(c)
			}
		default: // []string
			for i := 0; i < f.Len(); i++ {
				e := f.Index(i)
				if s, c := e.String(), p.clean(e.String()); c != s {
					e.SetString(c)
				}
			}
		}
	}
}
