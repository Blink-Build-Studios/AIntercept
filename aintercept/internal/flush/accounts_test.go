package flush

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// lookedUp is an account sighting from a lookup (a credential row's owner):
// the provider named it.
func lookedUp(acct, email, name string, ns int64) records.Record {
	r := sighting(acct, email, name, ns)
	r.Account.Verified = true
	return r
}

// accountRows is each accounts row: its email and name ('-' for none), whether
// each came from a lookup, and when a provider last confirmed the account (in
// minutes from t0, '-' for never).
func accountRows(t *testing.T, rs [][]records.Record) []string {
	t.Helper()
	db := fresh(t)
	for _, batch := range rs {
		write(t, db, batch...)
	}
	rows, err := db.Query(ctx(t), `SELECT concat_ws(' ', account_id, coalesce(email, '-'), email_verified::text, coalesce(name, '-'),
		name_verified::text, coalesce(((verified_ns - $1) / $2)::text, '-')) FROM accounts ORDER BY account_id`, t0, minute)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	return got
}

// A claim is the traffic's report, not the provider's (#155 item 5): a newer
// one never replaces what a lookup said, and an account is verified only when
// a provider named it, by a lookup or by its account response to a call with
// the credential (an observed owner).
func TestAccountLookupValuesWinOverReports(t *testing.T) {
	recs := []records.Record{
		lookedUp("acct1", "ada@example.com", "Ada", t0),
		sighting("acct1", "mallory@example.com", "Mallory", t0+minute), // a forged claim naming acct1
		sighting("acct2", "ada@example.com", "Ada", t0),                // a claim no lookup confirms
		credential("kh-3", "acct3", "lookup", t0+2*minute),             // an owner with no sighting
		sighting("acct4", "bo@example.com", "Bo", t0),
		credential("kh-4", "acct4", "observed", t0+minute), // its account response named it
		sighting("acct4", "", "Bob", t0+3*minute),          // a newer report, nothing verified to keep
	}
	want := []string{
		"acct1 ada@example.com true Ada true 0",
		"acct2 ada@example.com false Ada false -",
		"acct3 - false - false 2",
		"acct4 bo@example.com false Bob false 1",
	}
	orders := map[string][][]records.Record{"one flush": {recs}}
	var one, back [][]records.Record
	for i := range recs {
		one = append(one, recs[i:i+1])
		back = append(back, recs[len(recs)-1-i:len(recs)-i])
	}
	orders["one a flush"], orders["one a flush, newest first"] = one, back
	for name, rs := range orders {
		if got := accountRows(t, rs); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// Two lookups: the newer one wins, as two reports do.
func TestAccountNewerLookupWins(t *testing.T) {
	recs := []records.Record{lookedUp("acct1", "old@example.com", "Old", t0), lookedUp("acct1", "new@example.com", "New", t0+minute)}
	want := "[acct1 new@example.com true New true 1]"
	for _, rs := range [][][]records.Record{{recs}, {recs[1:], recs[:1]}} {
		if got := accountRows(t, rs); fmt.Sprint(got) != want {
			t.Errorf("got %v, want %s", got, want)
		}
	}
}
