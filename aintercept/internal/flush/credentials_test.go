package flush

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

func credential(keyHash, acct, source string, ns int64) records.Record {
	return records.Record{Kind: records.KindCredential, Credential: &records.Credential{
		KeyHash: keyHash, KeyHint: "sk-ant…" + keyHash[len(keyHash)-1:], AccountID: acct, Source: source, NS: ns,
	}}
}

func credentialRows(t *testing.T, rs ...records.Record) []string {
	t.Helper()
	db := fresh(t)
	write(t, db, rs...)
	rows, err := db.Query(ctx(t), `SELECT key_hash, key_hint, account_id, source, first_ns, verified_ns FROM credentials ORDER BY key_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kh, hint, acct, src string
		var first, verified int64
		if err := rows.Scan(&kh, &hint, &acct, &src, &first, &verified); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %d %d", kh, hint, acct, src, (first-t0)/minute, (verified-t0)/minute))
	}
	return got
}

// The newest sighting's account, source and hint; the earliest and latest
// times; many credentials to one account, in one flush or over several.
func TestCredentialsUpsert(t *testing.T) {
	recs := []records.Record{
		credential("kh-1", "acct1", "lookup", t0+2*minute),
		credential("kh-1", "acct1", "observed", t0+5*minute),
		credential("kh-1", "acct-old", "lookup", t0),
		credential("kh-2", "acct1", "observed", t0+minute),
		credential("kh-3", "acct2", "lookup", t0+3*minute),
	}
	want := []string{"kh-1 sk-ant…1 acct1 observed 0 5", "kh-2 sk-ant…2 acct1 observed 1 1", "kh-3 sk-ant…3 acct2 lookup 3 3"}
	if got := credentialRows(t, recs...); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("one flush:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	db := fresh(t)
	for i := len(recs) - 1; i >= 0; i-- { // one record a flush, newest first
		write(t, db, recs[i])
	}
	var n int
	if err := db.QueryRow(ctx(t), `SELECT count(*) FROM credentials WHERE account_id = 'acct1'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("acct1 has %d credentials (%v), want 2", n, err)
	}
	var acct, src string
	var first, verified int64
	if err := db.QueryRow(ctx(t), `SELECT account_id, source, first_ns, verified_ns FROM credentials WHERE key_hash = 'kh-1'`).Scan(&acct, &src, &first, &verified); err != nil ||
		acct != "acct1" || src != "observed" || first != t0 || verified != t0+5*minute {
		t.Errorf("flushed one by one: %s %s %d %d %v", acct, src, first, verified, err)
	}
}

// outcome is a credential record of outcome o at ns (handoff §11U): a person's
// names acct and org-1, an org-only's org-1 alone, a failure's its status.
func outcome(kh, o string, ns int64, status int64) records.Record {
	c := &records.Credential{KeyHash: kh, KeyHint: "sk-ant…" + o[:2], NS: ns, Outcome: o, HTTPStatus: status, NextNS: ns + 60*minute,
		Type: "anthropic-oauth", Provider: "anthropic", Host: "api.anthropic.com", Client: "claude-cli/2.1.308", Source: "lookup"}
	switch o {
	case "person":
		c.AccountID, c.OrgID, c.OrgName = "acct1", "org-1", "Example Co"
	case "org_only":
		c.OrgID, c.OrgName, c.Type = "org-1", "Example Co", "anthropic-oauth-inference"
	case "no_lookup":
		c.Source, c.Type = "", "anthropic-worker"
	default:
		c.Attempts = 1
	}
	return records.Record{Kind: records.KindCredential, Credential: c}
}

// credentialState is a credential's row: its owner (account, org, source,
// when verified) and its newest attempt's status, times in minutes from t0
// ('-' for NULL).
func credentialState(t *testing.T, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, kh string) string {
	t.Helper()
	var s string
	err := db.QueryRow(ctx(t), `SELECT concat_ws(' ', coalesce(account_id, '-'), coalesce(org_id, '-'), coalesce(org_name, '-'),
		coalesce(source, '-'), coalesce(((verified_ns - $2) / $3)::text, '-'), '|', coalesce(outcome, '-'), coalesce(http_status::text, '-'),
		coalesce(attempts::text, '-'), coalesce(((last_attempt_ns - $2) / $3)::text, '-'), coalesce(((next_attempt_ns - $2) / $3)::text, '-'),
		coalesce(credential_type, '-'), coalesce(provider, '-'), coalesce(host, '-'), coalesce(client, '-'),
		key_hint, (first_ns - $2) / $3) FROM credentials WHERE key_hash = $1`, kh, t0, minute).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A failure never erases a known owner: the row says who it was verified to
// at verified_ns, and that the newest attempt failed.
func TestCredentialFailureKeepsTheOwner(t *testing.T) {
	db := fresh(t)
	write(t, db, outcome("kh-1", "person", t0+minute, 0))
	write(t, db, outcome("kh-1", "refused", t0+5*minute, 401))
	want := "acct1 org-1 Example Co lookup 1 | refused 401 1 5 65 anthropic-oauth anthropic api.anthropic.com claude-cli/2.1.308 sk-ant…re 1"
	if got := credentialState(t, db, "kh-1"); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// A credential with no owner yet: its account, source and verified time are
// NULL; an organization alone sets the org and no account.
func TestCredentialWithoutAnOwner(t *testing.T) {
	db := fresh(t)
	write(t, db, outcome("kh-f", "unreachable", t0, 503), outcome("kh-o", "org_only", t0+2*minute, 0), outcome("kh-w", "no_lookup", t0, 0))
	for kh, want := range map[string]string{
		"kh-f": "- - - - - | unreachable 503 1 0 60 anthropic-oauth anthropic api.anthropic.com claude-cli/2.1.308 sk-ant…un 0",
		"kh-o": "- org-1 Example Co lookup 2 | org_only - - 2 62 anthropic-oauth-inference anthropic api.anthropic.com claude-cli/2.1.308 sk-ant…or 2",
		"kh-w": "- - - - - | no_lookup - - 0 60 anthropic-worker anthropic api.anthropic.com claude-cli/2.1.308 sk-ant…no 0",
	} {
		if got := credentialState(t, db, kh); got != want {
			t.Errorf("%s:\n got %s\nwant %s", kh, got, want)
		}
	}
}

// The newest record's status wins, and the newest owner, whatever order the
// records come in, in one flush or one a flush; at the same time, the same
// one always wins.
func TestCredentialNewestWinsInAnyOrder(t *testing.T) {
	recs := []records.Record{
		outcome("kh-1", "person", t0+minute, 0),
		outcome("kh-1", "unreachable", t0+2*minute, 503),
		outcome("kh-1", "refused", t0+3*minute, 403),
		outcome("kh-1", "no_lookup", t0+3*minute, 0), // a tie
		outcome("kh-1", "org_only", t0, 0),           // an older owner
	}
	var want string
	db := fresh(t)
	perm(len(recs), func(order []int) {
		for _, oneAFlush := range []bool{false, true} {
			if _, err := db.Exec(ctx(t), "TRUNCATE credentials"); err != nil {
				t.Fatal(err)
			}
			if oneAFlush {
				for _, i := range order {
					write(t, db, recs[i])
				}
			} else {
				var rs []records.Record
				for _, i := range order {
					rs = append(rs, recs[i])
				}
				write(t, db, rs...)
			}
			got := credentialState(t, db, "kh-1")
			if want == "" {
				want = got
				if !strings.HasPrefix(want, "acct1 org-1 Example Co lookup 1 | ") {
					t.Fatalf("owner: %s, want the person's (the newest owner)", want)
				}
			} else if got != want {
				t.Fatalf("order %v (one a flush %v):\n got %s\nwant %s", order, oneAFlush, got, want)
			}
		}
	})
}

// A cloud-session worker's token is named by its organization alone (issue
// #135): a later outcome that names a person replaces it, and an older one
// doesn't.
func TestWorkerOrgOnlyThenAPerson(t *testing.T) {
	worker := func(ns int64) records.Record {
		r := outcome("kh-w", "org_only", ns, 0)
		r.Credential.Type, r.Credential.Client = "anthropic-worker", "claude-code/2.1.335"
		return r
	}
	db := fresh(t)
	write(t, db, worker(t0))
	if got := credentialState(t, db, "kh-w"); !strings.HasPrefix(got, "- org-1 Example Co lookup 0 | org_only - - 0 60 anthropic-worker ") {
		t.Errorf("the worker's org: %s", got)
	}
	write(t, db, outcome("kh-w", "person", t0+5*minute, 0))
	if got := credentialState(t, db, "kh-w"); !strings.HasPrefix(got, "acct1 org-1 Example Co lookup 5 | person ") {
		t.Errorf("after a person was named: %s", got)
	}
	write(t, db, worker(t0+2*minute)) // an older org-only record, flushed late
	if got := credentialState(t, db, "kh-w"); !strings.HasPrefix(got, "acct1 org-1 Example Co lookup 5 | person ") {
		t.Errorf("an older org-only record replaced the person: %s", got)
	}
}

// perm calls f with every permutation of 0..n-1 (n small).
func perm(n int, f func([]int)) {
	a := make([]int, n)
	for i := range a {
		a[i] = i
	}
	var rec func(k int)
	rec = func(k int) {
		if k == n {
			f(append([]int(nil), a...))
			return
		}
		for i := k; i < n; i++ {
			a[k], a[i] = a[i], a[k]
			rec(k + 1)
			a[k], a[i] = a[i], a[k]
		}
	}
	rec(0)
}

// A record written before outcomes (an account, no outcome) is a person's.
func TestCredentialFromBeforeOutcomesIsAPerson(t *testing.T) {
	db := fresh(t)
	write(t, db, credential("kh-1", "acct1", "lookup", t0+minute))
	want := "acct1 - - lookup 1 | person - - 1 - - - - - sk-ant…1 1"
	if got := credentialState(t, db, "kh-1"); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// Every credential record is one lookup in its log (handoff §11V: the drawer's
// latest lookups), whatever it says: its time, outcome and status, once
// however often it's loaded or which pod's flush carries it.
func TestCredentialLookupLog(t *testing.T) {
	db := fresh(t)
	recs := []records.Record{
		outcome("kh-1", "unreachable", t0, 503),
		outcome("kh-1", "refused", t0+minute, 403),
		outcome("kh-1", "person", t0+2*minute, 0),
		credential("kh-2", "acct2", "lookup", t0), // from before outcomes: a person's
	}
	write(t, db, recs...)
	write(t, db, recs[1], recs[0]) // again, in another flush
	rows, err := db.Query(ctx(t), `SELECT concat_ws(' ', key_hash, (ns - $1) / $2, outcome, coalesce(http_status::text, '-'))
		FROM credential_lookups ORDER BY key_hash, ns`, t0, minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kh-1 0 unreachable 503", "kh-1 1 refused 403", "kh-1 2 person -", "kh-2 0 person -"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("lookups\n got %v\nwant %v", got, want)
	}
}

// A service-account key is a status value (handoff §11V.8): the newest record's.
func TestCredentialServiceAccount(t *testing.T) {
	db := fresh(t)
	svc := outcome("kh-s", "no_lookup", t0, 0)
	svc.Credential.ServiceAccount = true
	write(t, db, svc, outcome("kh-p", "no_lookup", t0, 0))
	for kh, want := range map[string]bool{"kh-s": true, "kh-p": false} {
		var got bool
		if err := db.QueryRow(ctx(t), "SELECT coalesce(service_account, false) FROM credentials WHERE key_hash = $1", kh).Scan(&got); err != nil || got != want {
			t.Errorf("%s: service_account %v (%v), want %v", kh, got, err, want)
		}
	}
}

// A credential's token kind (issue #159: its leading non-secret segments,
// identity's tokenKind) is the token's, the same in every record that names
// one: a record without one (an observed owner's) never erases it, and the
// greatest wins, in one flush or one a flush, in any order.
func TestCredentialTokenKind(t *testing.T) {
	kind := func(r records.Record, k string) records.Record {
		c := *r.Credential
		c.TokenKind = k
		r.Credential = &c
		return r
	}
	recs := []records.Record{
		kind(outcome("kh-1", "no_lookup", t0, 0), "sk-ant-admin01"),
		kind(outcome("kh-1", "org_only", t0+minute, 0), "sk-ant-admin01"),
		outcome("kh-1", "person", t0+2*minute, 0), // observed: no kind
	}
	db := fresh(t)
	perm(len(recs), func(order []int) {
		for _, oneAFlush := range []bool{false, true} {
			if _, err := db.Exec(ctx(t), "TRUNCATE credentials"); err != nil {
				t.Fatal(err)
			}
			var rs []records.Record
			for _, i := range order {
				if oneAFlush {
					write(t, db, recs[i])
				}
				rs = append(rs, recs[i])
			}
			if !oneAFlush {
				write(t, db, rs...)
			}
			var got *string
			if err := db.QueryRow(ctx(t), "SELECT token_kind FROM credentials WHERE key_hash = 'kh-1'").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == nil || *got != "sk-ant-admin01" {
				t.Fatalf("order %v (one a flush %v): token_kind %v", order, oneAFlush, got)
			}
		}
	})
	write(t, db, outcome("kh-2", "no_lookup", t0, 0))
	var got *string
	if err := db.QueryRow(ctx(t), "SELECT token_kind FROM credentials WHERE key_hash = 'kh-2'").Scan(&got); err != nil || got != nil {
		t.Errorf("a record from before kinds: token_kind %v (%v), want NULL", got, err)
	}
}
