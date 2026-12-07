package refresh

import (
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg/pgtest"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// chatterCall is a Claude Code settings fetch (catalog channel config) with no
// session, at `at`, ended a second later.
func chatterCall(id string, at int64) records.Record {
	r := call(id, "", at)
	r.Call.SessionID, r.Call.PromptID, r.Call.RequestClass = "", "", ""
	r.Call.Method, r.Call.Path, r.Call.OutputTokens = "GET", "/api/claude_code/settings", 0
	return r
}

// totals are a credential's counts every way the API reads them: the days
// (/attribution), the hours (the overview, the person summary) and the
// minutes, each stored plus retired.
const totals = `SELECT (SELECT sum(calls) FROM cred_days) AS day_calls, (SELECT sum(inference) FROM cred_days) AS day_inference,
		(SELECT sum(n + r_n) FROM cred_hours) AS hour_n, (SELECT sum(n_tx + r_n_tx) FROM cred_hours) AS hour_tx,
		(SELECT sum(n + r_n) FROM cred_minutes) AS minute_n, (SELECT sum(n_tx + r_n_tx) FROM cred_minutes) AS minute_tx`

// Retiring chatter deletes its old calls and leaves every count as it was:
// the minute's stored count drops by what its retired count rises by, the
// from-scratch check holds, and the model call and the recent chatter stay.
func TestRetireChatterKeepsCounts(t *testing.T) {
	db := fresh(t)
	old, recent := t0, t0+9*dayNS
	write(t, db, chatterCall("old-1", old), chatterCall("old-2", old+2e9), chatterCall("recent", recent), call("model", "s", old))
	drain(t, db)
	expect(t, row(t, db, "SELECT kind, scope_session_id FROM calls WHERE call_id = 'old-1'"), map[string]any{"kind": "config", "scope_session_id": nil})
	before := row(t, db, totals)

	n, err := RetireChatter(ctx(t), db, 3, DefaultChatterKinds, time.Unix(0, t0+10*dayNS), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("retired %d calls, want 2", n)
	}
	drain(t, db)
	expect(t, row(t, db, "SELECT string_agg(call_id, ' ' ORDER BY call_id) AS ids FROM calls"), map[string]any{"ids": "model recent"})
	expect(t, row(t, db, totals), before)
	expect(t, row(t, db, "SELECT n, n_tx, r_n, r_n_tx FROM cred_minutes WHERE kind = 'config' AND minute_ns = $1", old-old%minuteNS),
		map[string]any{"n": 0, "n_tx": 0, "r_n": 2, "r_n_tx": 2})
	checkScratch(t, db)

	// Again: nothing left to retire, nothing changes.
	if n, err := RetireChatter(ctx(t), db, 3, DefaultChatterKinds, time.Unix(0, t0+10*dayNS), time.Minute); err != nil || n != 0 {
		t.Fatalf("second run: %d, %v", n, err)
	}
	drain(t, db)
	expect(t, row(t, db, totals), before)
	checkScratch(t, db)
}

// A call some record of which can still come, a session's, a Codex call (the
// Codex session tab lists its sessionless calls) and a channel not named stay.
func TestRetireChatterKeepsWhatCanChange(t *testing.T) {
	db := fresh(t)
	open := chatterCall("open", t0)
	open.Kind, open.Call.EndNS = records.KindCallStart, 0
	swept := chatterCall("swept", t0)
	scoped := chatterCall("scoped", t0)
	scoped.Call.SessionID = "s"
	codex := chatterCall("codex", t0)
	codex.Call.Product = canon.ProductCodex
	other := chatterCall("other", t0)
	write(t, db, open, swept, scoped, codex, other)
	if _, err := db.Exec(ctx(t), "UPDATE calls SET swept = true WHERE call_id = 'swept'"); err != nil {
		t.Fatal(err)
	}
	drain(t, db)
	n, err := RetireChatter(ctx(t), db, 3, []string{"config"}, time.Unix(0, t0+10*dayNS), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := row(t, db, "SELECT string_agg(call_id, ' ' ORDER BY call_id) AS ids FROM calls")
	want := "codex open scoped swept"
	if s, _ := got["ids"].(string); n != 1 || s != want {
		t.Fatalf("retired %d, left %v; want 1 retired (other), left %q", n, got["ids"], want)
	}
	if n, err := RetireChatter(ctx(t), db, 3, []string{"analytics"}, time.Unix(0, t0+10*dayNS), time.Minute); err != nil || n != 0 {
		t.Fatalf("a channel with no calls: %d, %v", n, err)
	}
	drain(t, db)
	checkScratch(t, db)
}

// A reload (pg.Migrate with a `-- reload:` migration) empties retired_cred and
// marks the minutes that held retired counts: the counts come back from the
// calls the raw files reload, not twice; and with a raw file expired, what's
// stored is what's counted, the from-scratch check still holding.
func TestRetiredChatterReloads(t *testing.T) {
	for _, expired := range []bool{false, true} {
		db := fresh(t)
		rs := []records.Record{chatterCall("a", t0), chatterCall("b", t0+3e9), call("model", "s", t0)}
		write(t, db, rs...)
		drain(t, db)
		before := row(t, db, totals)
		if _, err := RetireChatter(ctx(t), db, 3, DefaultChatterKinds, time.Unix(0, t0+10*dayNS), time.Minute); err != nil {
			t.Fatal(err)
		}
		drain(t, db)
		if _, err := pg.Migrate(ctx(t), db, pgtest.Chain("-- reload: calls\nSELECT 1;"), false); err != nil {
			t.Fatal(err)
		}
		if expired {
			write(t, db, rs[2]) // the chatter's raw file is gone; the model call's isn't
		} else {
			write(t, db, rs...)
		}
		drain(t, db)
		if expired {
			expect(t, row(t, db, "SELECT sum(r_n) AS r, sum(n) FILTER (WHERE kind = 'config') AS chatter FROM cred_minutes"),
				map[string]any{"r": 0, "chatter": nil})
		} else {
			expect(t, row(t, db, totals), before)
		}
		checkScratch(t, db)
	}
}

// Retention trims retired_cred with the rollups, at the same cut.
func TestRetainTrimsRetiredCred(t *testing.T) {
	db := fresh(t)
	write(t, db, chatterCall("old", t0), chatterCall("kept", t0+12*dayNS))
	drain(t, db)
	if _, err := RetireChatter(ctx(t), db, 3, DefaultChatterKinds, time.Unix(0, t0+20*dayNS), time.Minute); err != nil {
		t.Fatal(err)
	}
	drain(t, db)
	if _, err := Retain(ctx(t), db, 15, time.Unix(0, t0+20*dayNS)); err != nil {
		t.Fatal(err)
	}
	drain(t, db)
	expect(t, row(t, db, "SELECT count(*) AS n, min(minute_ns) AS m FROM retired_cred"),
		map[string]any{"n": 1, "m": float64(t0 + 12*dayNS - (t0+12*dayNS)%minuteNS)})
	checkScratch(t, db)
}
