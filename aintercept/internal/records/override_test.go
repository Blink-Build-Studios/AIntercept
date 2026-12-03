package records

import (
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// Override mode (docs/OVERRIDE.md): the alias and the org check ride every
// record of the call: its start (from the request's headers row), its end,
// a disconnect's end, and a WebSocket's turns and connection.
func TestOverrideAliasAndCheck(t *testing.T) {
	stamp := func(e events.Event, check string) events.Event {
		e.Alias, e.OrgCheck = "claude.example.com", check
		return e
	}
	h := stamp(hdr("o1", true, ccHeaders), "allowed")
	c := stamp(complete("o1", ccClient), "mismatch") // the response named another org
	dh := stamp(hdr("o2", true, ccHeaders), "unknown")
	d := disconnect("o2")
	wh := stamp(wsHdr("w1"), "allowed")
	ws, wt, wc := stamp(wsTurnStart("w1", 1, "t1"), "allowed"), stamp(wsTurn("w1", 1, "t1"), "allowed"), stamp(wsConn("w1"), "allowed")
	plain := hdr("p1", true, ccHeaders)
	rows := []events.Event{h, c, dh, d, wh, ws, wt, wc, plain, complete("p1", ccClient)}
	a := NewAssembler("inc")
	var recs []Record
	for i := range rows {
		recs = append(recs, a.Apply(&rows[i], line(rows[i]), "f")...)
	}
	recs = append(recs, a.Flush()...)
	want := map[string]string{"o1": "mismatch", "o2": "unknown", "w1#1": "allowed", "w1": "allowed", "p1": ""}
	seen := map[string]bool{}
	for _, r := range recs {
		if r.Call == nil || (r.Kind != KindCallStart && r.Kind != KindCallEnd && r.Kind != KindWSConnection) {
			continue
		}
		w, ok := want[r.CallID]
		if !ok {
			continue
		}
		seen[r.CallID] = true
		if r.Kind == KindCallStart && r.CallID == "o1" {
			w = "allowed" // its start is from the headers row, before the response
		}
		alias := "claude.example.com"
		if r.CallID == "p1" {
			alias = ""
		}
		if r.Call.Alias != alias || r.Call.OrgCheck != w {
			t.Errorf("%s %s: alias %q, org_check %q; want %q, %q", r.CallID, r.Kind, r.Call.Alias, r.Call.OrgCheck, alias, w)
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("no record of %s", id)
		}
	}
}
