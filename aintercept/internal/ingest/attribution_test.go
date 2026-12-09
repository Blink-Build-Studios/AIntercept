package ingest

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/process"
)

// A call attributed to its credential's verified owner rather than the
// account it reports is counted on /metrics once its file is loaded (#166).
func TestAMismatchIsCountedOnMetrics(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	s := process.DirStore{Root: root}
	if _, err := db.Exec(ctx(t), `INSERT INTO credentials (key_hash, key_hint, account_id, source, first_ns, verified_ns, outcome, last_attempt_ns)
		VALUES ('kh1', 'sk-ant…1', 'acct-owner', 'lookup', 1, 1, 'person', 1)`); err != nil {
		t.Fatal(err)
	}
	put(t, root, rawKey(time.Now(), "pod-a", 1), rawFileWith(t, "f1", 3, func(i int, c *canon.Request) {
		c.PersonID = []string{"acct-forged", "acct-owner", ""}[i]
	}))
	if _, _, err := List(ctx(t), db, s, ""); err != nil {
		t.Fatal(err)
	}
	before := Mismatched()
	if got := loadAll(t, db, s); len(got) != 1 {
		t.Fatalf("loaded %v", got)
	}
	if n := Mismatched() - before; n != 1 {
		t.Errorf("%d mismatches counted, want 1", n)
	}
	rec := httptest.NewRecorder()
	Handler(db).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if want := fmt.Sprintf("aintercept_ingest_account_mismatch_total %d\n", Mismatched()); !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("/metrics:\n%s\nwant %q", rec.Body, want)
	}
	var accts string
	if err := db.QueryRow(ctx(t), `SELECT string_agg(account_id || ' ' || coalesce(reported_account_id, '-'), ', ' ORDER BY call_id)
		FROM calls`).Scan(&accts); err != nil || accts != "acct-owner acct-forged, acct-owner acct-owner, acct-owner -" {
		t.Errorf("calls: %s (%v)", accts, err)
	}
}
