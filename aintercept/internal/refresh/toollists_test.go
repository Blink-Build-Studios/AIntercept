package refresh

import (
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/flush"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// withTools is call id of session s at `at`, carrying the tool list names.
func withTools(id, s string, at int64, names ...string) records.Record {
	r := call(id, s, at)
	r.Call.ToolsOffered = canon.Marshal(names)
	return r
}

// Retention deletes the tool lists no retained call carries (item 4 of #155):
// a list's last_ns is the newest call that carried it, so the lists to go are
// an index range below the cut, never a scan of calls.
func TestRetainDeletesToolListsNoCallCarries(t *testing.T) {
	db := fresh(t)
	gone, kept := flush.ToolListHash(canon.Marshal([]string{"Old"})), flush.ToolListHash(canon.Marshal([]string{"Bash", "Read"}))
	write(t, db, withTools("old", "s", t0, "Old"), withTools("old-b", "s", t0+time.Minute.Nanoseconds(), "Bash", "Read"))
	write(t, db, withTools("new-b", "s2", t0+9*dayNS, "Bash", "Read")) // the same list, carried again later
	expect(t, row(t, db, "SELECT last_ns FROM tool_lists WHERE hash = $1", kept), map[string]any{"last_ns": float64(t0 + 9*dayNS)})
	// An older call seen late never moves it back.
	write(t, db, withTools("late-b", "s", t0+2*time.Minute.Nanoseconds(), "Bash", "Read"))
	expect(t, row(t, db, "SELECT last_ns FROM tool_lists WHERE hash = $1", kept), map[string]any{"last_ns": float64(t0 + 9*dayNS)})
	drain(t, db)

	if _, err := Retain(ctx(t), db, 3, time.Unix(0, t0+10*dayNS)); err != nil {
		t.Fatal(err)
	}
	expect(t, row(t, db, "SELECT count(*) AS n, min(hash) AS h FROM tool_lists"), map[string]any{"n": 1, "h": kept})
	expect(t, row(t, db, "SELECT count(*) AS n FROM tool_lists WHERE hash = $1", gone), map[string]any{"n": 0})
	// The list a retained call names is still there to read (handoff §11S).
	expect(t, row(t, db, `SELECT count(*) AS n FROM calls c JOIN tool_lists l ON l.hash = c.tools_list`), map[string]any{"n": 1})
	drain(t, db)
	checkScratch(t, db)
}

// A list's last_ns moves forward at most once an hour of call time, so
// loading a busy session's calls doesn't rewrite its list's row with each
// file; retention keeps an hour more than the cut to make up for it.
func TestToolListLastNSMovesHourly(t *testing.T) {
	db := fresh(t)
	mn := time.Minute.Nanoseconds()
	h := t0 + hourNS // on the hour
	list := flush.ToolListHash(canon.Marshal([]string{"Bash"}))
	write(t, db, withTools("a", "s", h-10*mn, "Bash"))
	write(t, db, withTools("b", "s", h+10*mn, "Bash"))
	expect(t, row(t, db, "SELECT last_ns FROM tool_lists WHERE hash = $1", list), map[string]any{"last_ns": float64(h - 10*mn)})
	// The cut falls between a and b: a goes, b stays, and so does the list b
	// carries, though its stored last_ns is a's.
	if _, err := Retain(ctx(t), db, 1, time.Unix(0, h+dayNS+5*mn)); err != nil {
		t.Fatal(err)
	}
	expect(t, row(t, db, "SELECT (SELECT count(*) FROM calls) AS calls, (SELECT count(*) FROM tool_lists) AS lists"),
		map[string]any{"calls": 1, "lists": 1})
	write(t, db, withTools("c", "s", h+71*mn, "Bash"))
	expect(t, row(t, db, "SELECT last_ns FROM tool_lists WHERE hash = $1", list), map[string]any{"last_ns": float64(h + 71*mn)})
}
