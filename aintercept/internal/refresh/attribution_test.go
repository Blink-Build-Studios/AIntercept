package refresh

import (
	"fmt"
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// attributed is session s's visible call at `at` with credential kh, reporting
// account reported.
func attributed(id, s, kh, reported string, at int64) records.Record {
	r := pcall(id, s, "p-"+id, at)
	r.Call.KeyHash, r.Call.PersonID, r.Call.DeviceID = kh, reported, "dev1"
	return r
}

func lookup(kh, acct string, ns int64) records.Record {
	return records.Record{Kind: records.KindCredential, Credential: &records.Credential{KeyHash: kh, KeyHint: "sk-ant…1",
		AccountID: acct, Source: "lookup", NS: ns, Outcome: "person"}}
}

// A call's account is its credential's verified owner (#166): the owner's
// days count it and the reported account's don't, and a lookup that lands
// after the calls moves them, their sessions and both accounts' days. The
// rollups then equal what they'd be from scratch.
func TestAttributionRollups(t *testing.T) {
	db := fresh(t)
	day := t0 - t0%dayNS
	days := func() string {
		t.Helper()
		return fmt.Sprint(row(t, db, `SELECT (SELECT coalesce(jsonb_agg(account_id || ' ' || (day_ns - $1) / $2 || ' ' || sessions
				ORDER BY account_id, day_ns), '[]') FROM account_days) AS days,
			(SELECT coalesce(jsonb_agg(session_id || ' ' || coalesce(person_id, '-') || ' ' || unattributed ORDER BY session_id), '[]')
				FROM sessions) AS sessions`, day, dayNS))
	}
	// A verified owner from the start: the forged account gets nothing.
	write(t, db, lookup("kh-1", "acct-owner", t0), attributed("a", "s1", "kh-1", "acct-forged", t0+minute))
	drain(t, db)
	if got, want := days(), "map[days:[acct-owner 0 1] sessions:[s1 acct-owner false]]"; got != want {
		t.Errorf("verified from the start:\n got %s\nwant %s", got, want)
	}
	checkScratch(t, db)

	// Calls before their credential's lookup are the reported account's until it lands.
	write(t, db, attributed("b", "s2", "kh-2", "acct-x", t0+2*minute), attributed("c", "s3", "kh-2", "", t0+dayNS))
	drain(t, db)
	if got, want := days(), "map[days:[acct-owner 0 1 acct-x 0 1] sessions:[s1 acct-owner false s2 acct-x false s3 - true]]"; got != want {
		t.Errorf("before the lookup:\n got %s\nwant %s", got, want)
	}
	write(t, db, lookup("kh-2", "acct-owner", t0+3*minute))
	drain(t, db)
	if got, want := days(), "map[days:[acct-owner 0 2 acct-owner 1 1] sessions:[s1 acct-owner false s2 acct-owner false s3 acct-owner false]]"; got != want {
		t.Errorf("after the lookup:\n got %s\nwant %s", got, want)
	}
	checkScratch(t, db)

	// A newer lookup naming another owner moves them again.
	write(t, db, lookup("kh-2", "acct-new", t0+4*minute))
	drain(t, db)
	if got, want := days(), "map[days:[acct-new 0 1 acct-new 1 1 acct-owner 0 1] sessions:[s1 acct-owner false s2 acct-new false s3 acct-new false]]"; got != want {
		t.Errorf("after an owner change:\n got %s\nwant %s", got, want)
	}
	checkScratch(t, db)
}
