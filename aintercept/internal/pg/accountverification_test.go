package pg_test

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg/pgtest"
)

// The account verification migration (#155 item 5) marks the accounts a
// provider has named, from the credentials it named them for, in place: an
// account only claims name stays unverified, and every stored value stays a
// report until the account's next lookup outranks it.
func TestAccountVerificationMarksTheAccountsProvidersNamed(t *testing.T) {
	const name = "account_verification"
	before, after := fstest.MapFS{}, fstest.MapFS{}
	names, _ := fs.Glob(pg.Migrations, "*.sql")
	found := false
	for _, n := range names {
		b, _ := fs.ReadFile(pg.Migrations, n)
		after[n] = &fstest.MapFile{Data: b}
		if strings.Contains(n, name) {
			found = true
		}
		if !found {
			before[n] = &fstest.MapFile{Data: b}
		}
	}
	if !found {
		t.Fatalf("no %s migration", name)
	}
	p := open(t, pgtest.Fresh(t))
	c := ctx(t)
	if _, err := pg.Migrate(c, p, before, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(c, `INSERT INTO accounts (account_id, email, email_ns, name, name_ns, seen_ns) VALUES
		('acct-looked-up', 'ada@example.com', 1, 'Ada', 1, 5),
		('acct-claimed', 'ada@example.com', 2, 'Mallory', 2, 6);
		INSERT INTO credentials (key_hash, key_hint, account_id, source, first_ns, verified_ns, outcome, last_attempt_ns) VALUES
		('kh-1', 'sk-ant…1', 'acct-looked-up', 'lookup', 1, 3, 'person', 3),
		('kh-2', 'sk-ant…2', 'acct-looked-up', 'observed', 1, 4, 'person', 4),
		('kh-3', 'eyJh…3', NULL, NULL, 2, NULL, 'refused', 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Migrate(c, p, after, true); err != nil {
		t.Fatal(err)
	}
	rs, err := p.Query(c, `SELECT concat_ws(' ', account_id, email, email_verified::text, name, name_verified::text,
		coalesce(verified_ns::text, '-')) FROM accounts ORDER BY account_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var got []string
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	want := []string{"acct-claimed ada@example.com false Mallory false -", "acct-looked-up ada@example.com false Ada false 4"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("accounts:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
