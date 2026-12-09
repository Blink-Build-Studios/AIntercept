package flush

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// A call's account is its credential's verified owner when a lookup has named
// one, whatever account the client reports (#166): calls.account_id is the
// attributed account, calls.reported_account_id what the client sent, and
// account_verified which it is.

// acall is a visible Claude Code model call of session s at `at`: its
// credential kh and the account it reports, from device dev.
func acall(id, s, kh, reported, dev string, at int64) records.Record {
	r := end(id, s, at, at+5)
	r.Call.KeyHash, r.Call.PersonID, r.Call.DeviceID, r.Call.PromptID = kh, reported, dev, ""
	return r
}

// owner is a lookup naming acct the owner of credential kh at ns.
func owner(kh, acct string, ns int64) records.Record { return credential(kh, acct, "lookup", ns) }

// attribution is what attribution writes, times in minutes from t0: each
// call's account, the account it reported and whether its account is
// verified; each session's accounts; each account's devices.
func attribution(t *testing.T, db *pgxpool.Pool) []string {
	t.Helper()
	rows, err := db.Query(ctx(t), `SELECT x FROM (
		SELECT 'call ' || concat_ws(' ', call_id, coalesce(account_id, '-'), coalesce(reported_account_id, '-'),
			CASE WHEN account_verified THEN 'verified' ELSE 'unverified' END) AS x FROM calls
		UNION ALL SELECT 'session ' || concat_ws(' ', session_id, account_id, (first_ns - $1) / $2, (last_ns - $1) / $2) FROM session_accounts
		UNION ALL SELECT 'device ' || concat_ws(' ', account_id, device_id, coalesce(agent, '-'), coalesce(version, '-'),
			(first_ns - $1) / $2, (last_ns - $1) / $2) FROM account_devices) y ORDER BY x`, t0, minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// truncate empties what a flush writes, for the next order.
func truncate(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	if _, err := db.Exec(ctx(t), "TRUNCATE "+strings.Join(Tables, ", ")+", tool_lists"); err != nil {
		t.Fatal(err)
	}
}

// everyOrder writes recs in every order, all in one flush and one a flush,
// and holds what attribution wrote to want each time.
func everyOrder(t *testing.T, recs []records.Record, want []string) {
	t.Helper()
	orders(t, recs, want, func(f func([]int)) { perm(len(recs), f) })
}

// bothWays is everyOrder for the records' order and its reverse.
func bothWays(t *testing.T, recs []records.Record, want []string) {
	t.Helper()
	orders(t, recs, want, func(f func([]int)) {
		fwd, back := make([]int, len(recs)), make([]int, len(recs))
		for i := range recs {
			fwd[i], back[i] = i, len(recs)-1-i
		}
		f(fwd)
		f(back)
	})
}

func orders(t *testing.T, recs []records.Record, want []string, each func(func([]int))) {
	t.Helper()
	db := fresh(t)
	write(t, db, recs...)
	same(t, "one flush", attribution(t, db), want)
	each(func(order []int) {
		truncate(t, db)
		for _, i := range order {
			write(t, db, recs[i])
		}
		same(t, fmt.Sprintf("one a flush, in order %v", order), attribution(t, db), want)
	})
}

// A call reporting an account its credential's verified owner isn't is
// attributed to the owner: its row, its session's accounts and the owner's
// devices; the reported account is kept on the call, and gets nothing.
func TestAttributionVerifiedOwnerWins(t *testing.T) {
	everyOrder(t, []records.Record{
		owner("kh-1", "acct-owner", t0),
		acall("a", "s", "kh-1", "acct-forged", "dev1", t0+minute),
		acall("b", "s", "kh-1", "acct-owner", "dev1", t0+2*minute), // agrees
	}, []string{
		"call a acct-owner acct-forged verified",
		"call b acct-owner acct-owner verified",
		"device acct-owner dev1 claude_code 2.0.1 1 2",
		"session s acct-owner 1 2",
	})
}

// A call no lookup has named an owner for keeps its reported account,
// unverified: no credential record, one whose lookups all failed, one the
// proxy doesn't look up, and a call with no credential.
func TestAttributionUnverifiedKeepsReported(t *testing.T) {
	noKey := acall("d", "s", "", "acct4", "dev1", t0+3*minute)
	bothWays(t, []records.Record{
		acall("a", "s", "kh-1", "acct1", "dev1", t0),
		outcome("kh-2", "refused", t0, 401),
		acall("b", "s", "kh-2", "acct2", "dev1", t0+minute),
		outcome("kh-3", "no_lookup", t0, 0),
		acall("c", "s", "kh-3", "acct3", "dev1", t0+2*minute),
		noKey,
	}, []string{
		"call a acct1 acct1 unverified",
		"call b acct2 acct2 unverified",
		"call c acct3 acct3 unverified",
		"call d acct4 acct4 unverified",
		"device acct1 dev1 claude_code 2.0.1 0 0",
		"device acct2 dev1 claude_code 2.0.1 1 1",
		"device acct3 dev1 claude_code 2.0.1 2 2",
		"device acct4 dev1 claude_code 2.0.1 3 3",
		"session s acct1 0 0",
		"session s acct2 1 1",
		"session s acct3 2 2",
		"session s acct4 3 3",
	})
}

// An org-only credential (a lookup that named an organization and no
// account) keeps its calls' reported account, unverified; and a newer
// org-only record takes a credential's account away (credentials.account_id
// is NULL again), so its calls go back to what they reported.
func TestAttributionOrgOnlyKeepsReported(t *testing.T) {
	bothWays(t, []records.Record{
		outcome("kh-p", "person", t0, 0), // names acct1: b is acct1's, until
		acall("b", "s2", "kh-p", "acct-r", "dev1", t0+2*minute),
		outcome("kh-p", "org_only", t0+5*minute, 0), // the newer record names no account
		outcome("kh-o", "org_only", t0, 0),
		acall("a", "s", "kh-o", "acct-r", "dev1", t0+minute),
	}, []string{
		"call a acct-r acct-r unverified",
		"call b acct-r acct-r unverified",
		"device acct-r dev1 claude_code 2.0.1 1 2",
		"session s acct-r 1 1",
		"session s2 acct-r 2 2",
	})
}

// Late verification and an owner change, in every order: a credential's
// calls flushed before its lookup are attributed again when it lands, and
// again when a newer lookup names another owner (an older one changes
// nothing). The reported account keeps what other credentials' calls still
// give it, shrunk to them; what only the moved calls gave it goes.
func TestAttributionLateVerificationAndOwnerChange(t *testing.T) {
	everyOrder(t, []records.Record{
		owner("kh-1", "acct-y", t0),
		owner("kh-1", "acct-z", t0+10*minute), // newer: the owner now
		acall("a", "s1", "kh-1", "acct-x", "dev1", t0+minute),
		acall("b", "s1", "kh-2", "acct-x", "dev1", t0+2*minute), // another credential, unverified
		acall("c", "s2", "kh-1", "acct-x", "dev2", t0+3*minute),
	}, []string{
		"call a acct-z acct-x verified",
		"call b acct-x acct-x unverified",
		"call c acct-z acct-x verified",
		"device acct-x dev1 claude_code 2.0.1 2 2",
		"device acct-z dev1 claude_code 2.0.1 1 1",
		"device acct-z dev2 claude_code 2.0.1 3 3",
		"session s1 acct-x 2 2",
		"session s1 acct-z 1 1",
		"session s2 acct-z 3 3",
	})
}

// A call with no reported account is attributed to its credential's verified
// owner too.
func TestAttributionFillsAnUnreportedAccount(t *testing.T) {
	everyOrder(t, []records.Record{
		owner("kh-1", "acct-owner", t0),
		acall("a", "s", "kh-1", "", "dev1", t0+minute),
	}, []string{
		"call a acct-owner - verified",
		"device acct-owner dev1 claude_code 2.0.1 1 1",
		"session s acct-owner 1 1",
	})
}

// Re-attribution marks what it changed dirty: the moved calls' minutes (and
// so their sessions), and the old and new accounts' days, every day of the
// sessions the old account left.
func TestReattributionMarksRollups(t *testing.T) {
	db := fresh(t)
	day := t0 - t0%(24*60*minute)
	write(t, db, acall("a", "s", "kh-1", "acct-x", "dev1", t0+minute))
	if _, err := db.Exec(ctx(t), `TRUNCATE dirty`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx(t), `INSERT INTO session_hours (session_id, hour_ns, model_calls, main_calls, subagent_calls, hidden_calls, outputs_known,
			requests, requests_hidden) VALUES ('s', $1, 1, 1, 0, 0, 0, '{}', '{}'), ('s', $2, 1, 1, 0, 0, 0, '{}', '{}')`, day, day-60*minute); err != nil {
		t.Fatal(err)
	}
	write(t, db, owner("kh-1", "acct-y", t0))
	rows, err := db.Query(ctx(t), "SELECT kind || ' ' || key FROM dirty WHERE kind IN ('minute', 'account_day') ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	same(t, "dirty", got, []string{
		fmt.Sprintf("account_day acct-x/%d", day-24*60*minute),
		fmt.Sprintf("account_day acct-x/%d", day),
		fmt.Sprintf("account_day acct-y/%d", day),
		fmt.Sprintf("minute s/%d", t0+minute),
	})
}

// Rows retention deleted the calls of are kept: a pair whose first time
// predates every call still stored stands for calls no longer there, so the
// old account keeps it when the calls that are left move away.
func TestReattributionKeepsWhatRetentionDeleted(t *testing.T) {
	db := fresh(t)
	write(t, db, acall("old", "s", "kh-2", "acct-x", "dev1", t0), acall("a", "s", "kh-1", "acct-x", "dev1", t0+minute))
	if _, err := db.Exec(ctx(t), "DELETE FROM calls WHERE call_id = 'old'"); err != nil {
		t.Fatal(err)
	}
	write(t, db, owner("kh-1", "acct-y", t0))
	same(t, "after retention and a lookup", attribution(t, db), []string{
		"call a acct-y acct-x verified",
		"device acct-x dev1 claude_code 2.0.1 0 0",
		"device acct-y dev1 claude_code 2.0.1 1 1",
		"session s acct-x 0 0",
		"session s acct-y 1 1",
	})
}

// A flush counts the calls it attributes away from the account they report
// (/metrics): the calls its own records write, and the calls a lookup it
// carries moves. A call that already disagreed isn't counted again.
func TestAttributionCountsMismatches(t *testing.T) {
	db := fresh(t)
	writeTx := func(rs ...records.Record) Stats {
		t.Helper()
		var st Stats
		if err := pgx.BeginFunc(ctx(t), db, func(tx pgx.Tx) (err error) {
			st, err = WriteTx(ctx(t), tx, "pod-1", rs, "", nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := writeTx(acall("a", "s", "kh-1", "acct-x", "dev1", t0), acall("b", "s", "kh-1", "", "dev1", t0)); st.Mismatched != 0 {
		t.Errorf("no owner yet: %d mismatched, want 0", st.Mismatched)
	}
	if st := writeTx(owner("kh-1", "acct-y", t0)); st.Mismatched != 1 { // a moves; b reported nothing
		t.Errorf("the lookup: %d mismatched, want 1", st.Mismatched)
	}
	if st := writeTx(owner("kh-1", "acct-z", t0+minute)); st.Mismatched != 0 { // a already disagreed
		t.Errorf("an owner change: %d mismatched, want 0", st.Mismatched)
	}
	if st := writeTx(acall("c", "s", "kh-1", "acct-x", "dev1", t0+minute), acall("d", "s", "kh-1", "acct-z", "dev1", t0)); st.Mismatched != 1 {
		t.Errorf("new calls: %d mismatched, want 1", st.Mismatched)
	}
	var n int
	if err := db.QueryRow(ctx(t), "SELECT count(*) FROM calls WHERE reported_account_id <> account_id").Scan(&n); err != nil || n != 2 {
		t.Errorf("%d calls disagree (%v), want 2", n, err)
	}
}

// Two flushes at once can't leave a credential's calls on their reported
// account: a flush writing a credential's calls and one carrying its lookup
// take turns on the credential, whichever starts first.
func TestAttributionConcurrentFlushes(t *testing.T) {
	for _, first := range []string{"calls", "lookup"} {
		t.Run(first+" first", func(t *testing.T) {
			db := fresh(t)
			calls := []records.Record{acall("a", "s", "kh-1", "acct-x", "dev1", t0)}
			lookup := []records.Record{owner("kh-1", "acct-y", t0)}
			held, other := calls, lookup
			if first == "lookup" {
				held, other = lookup, calls
			}
			tx, err := db.Begin(ctx(t))
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // after a commit, or a failure with nothing to report
			if _, err := WriteTx(ctx(t), tx, "pod-1", held, "", nil); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- Write(ctx(t), db, "pod-2", other) }()
			select {
			case err := <-done:
				t.Errorf("the second flush didn't wait for the first (%v)", err)
				done <- err
			case <-time.After(300 * time.Millisecond):
			}
			if err := tx.Commit(ctx(t)); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			same(t, "after both", attribution(t, db), []string{
				"call a acct-y acct-x verified",
				"device acct-y dev1 claude_code 2.0.1 0 0",
				"session s acct-y 0 0",
			})
		})
	}
}

// Collapse attributes with the owners Postgres has: a newer lookup in the
// records wins over the stored owner and is a change to apply to the
// credential's stored calls; an older one changes nothing.
func TestCollapseAttributes(t *testing.T) {
	stored := map[string]Owner{"kh-1": {AccountID: "acct-y", Source: "lookup", Verified: t0 + minute}}
	rows := collapse([]records.Record{acall("a", "s", "kh-1", "acct-x", "dev1", t0)}, stored)
	if c := rows.Calls[0]; c.Account != "acct-y" || !c.Verified || rows.Mismatched != 1 || len(rows.Changes) != 0 {
		t.Errorf("stored owner: call %s verified %v, %d mismatched, changes %v", c.Account, c.Verified, rows.Mismatched, rows.Changes)
	}
	if want := []Span{{A: "s", B: "acct-y", First: t0, Last: t0}}; !reflect.DeepEqual(rows.SessionAccounts, want) {
		t.Errorf("session_accounts %+v, want %+v", rows.SessionAccounts, want)
	}
	rows = collapse([]records.Record{owner("kh-1", "acct-old", t0), acall("a", "s", "kh-1", "acct-x", "dev1", t0)}, stored)
	if c := rows.Calls[0]; c.Account != "acct-y" || len(rows.Changes) != 0 {
		t.Errorf("an older lookup: call %s, changes %v", c.Account, rows.Changes)
	}
	rows = collapse([]records.Record{owner("kh-1", "acct-z", t0+2*minute), acall("a", "s", "kh-1", "acct-x", "dev1", t0)}, stored)
	if c := rows.Calls[0]; c.Account != "acct-z" || !reflect.DeepEqual(rows.Changes, []Change{{KeyHash: "kh-1", Account: "acct-z"}}) {
		t.Errorf("a newer lookup: call %s, changes %v", c.Account, rows.Changes)
	}
}
