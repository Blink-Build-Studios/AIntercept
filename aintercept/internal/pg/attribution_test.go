package pg_test

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg/pgtest"
)

// The call attribution migration (#166) keeps what each stored call reported
// (its account_id until now) as reported_account_id, and marks verified the
// calls whose account is their credential's verified owner; it moves no call.
func TestCallAttributionKeepsWhatCallsReported(t *testing.T) {
	const name = "call_attribution"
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
	if _, err := p.Exec(c, `INSERT INTO credentials (key_hash, key_hint, account_id, source, first_ns, verified_ns, outcome, last_attempt_ns) VALUES
		('kh-1', 'sk-ant…1', 'acct-owner', 'lookup', 1, 3, 'person', 3),
		('kh-2', 'eyJh…2', NULL, NULL, 2, NULL, 'refused', 2);
		INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, account_id, key_hash) VALUES
		('agrees', 'agrees', 'model', false, false, 'acct-owner', 'kh-1'),
		('disagrees', 'disagrees', 'model', false, false, 'acct-x', 'kh-1'),
		('no-owner', 'no-owner', 'model', false, false, 'acct-y', 'kh-2'),
		('no-key', 'no-key', 'model', false, false, 'acct-z', NULL),
		('no-account', 'no-account', 'model', false, false, NULL, 'kh-1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Migrate(c, p, after, true); err != nil {
		t.Fatal(err)
	}
	rs, err := p.Query(c, `SELECT concat_ws(' ', call_id, coalesce(account_id, '-'), coalesce(reported_account_id, '-'), account_verified::text)
		FROM calls ORDER BY call_id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rs, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agrees acct-owner acct-owner true", "disagrees acct-x acct-x false", "no-account - - false",
		"no-key acct-z acct-z false", "no-owner acct-y acct-y false"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
