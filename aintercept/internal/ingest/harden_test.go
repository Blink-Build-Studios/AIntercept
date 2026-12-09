package ingest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/process"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/refresh"
)

// Untrusted request fields can't keep raw files out of Postgres or exhaust a
// worker (#155, items 1, 2 and 4; docs/PIPELINE.md §2.2, §3.1).

// incompressible is n bytes Postgres can't compress below the btree limit.
func incompressible(t testing.TB, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawStdEncoding.EncodeToString(b)[:n]
}

// A raw file with one oversized value (a previous response id over the
// 2,704-byte btree limit) loads, and so do the other calls in it: the value is
// capped as the worker reads the record.
func TestAnOversizedValueDoesNotKeepAFileOut(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	s := process.DirStore{Root: root}
	big, acct := incompressible(t, 6000), incompressible(t, 6000)
	k := rawKey(time.Now(), "pod-a", 1)
	put(t, root, k, rawFileWith(t, "f1", 3, func(i int, c *canon.Request) {
		if i == 1 {
			c.PreviousMessageID, c.PersonID, c.MessageID = big, acct, big+"m"
		}
	}))
	if _, _, err := List(ctx(t), db, s, ""); err != nil {
		t.Fatal(err)
	}
	if got := loadAll(t, db, s); len(got) != 1 {
		t.Fatalf("loaded %v", got)
	}
	var calls int
	var parent, person string
	if err := db.QueryRow(ctx(t), `SELECT (SELECT count(*) FROM calls), (SELECT parent_message_id FROM calls WHERE call_id = 'f1-c1'),
		(SELECT account_id FROM calls WHERE call_id = 'f1-c1')`).Scan(&calls, &parent, &person); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || parent != canon.CapText(big) || person != canon.CapText(acct) {
		t.Fatalf("%d calls; parent %d bytes, account %d bytes", calls, len(parent), len(person))
	}
}

// A tool list over the cap is stored capped (item 4): at most MaxTools names
// of at most MaxToolNameBytes, and its call names it by the capped list's hash.
func TestAToolListOverTheCapIsStoredCapped(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	s := process.DirStore{Root: root}
	tools := make([]string, 5000)
	for i := range tools {
		tools[i] = fmt.Sprintf("%05d_%s", i, incompressible(t, 300))
	}
	put(t, root, rawKey(time.Now(), "pod-a", 1), rawFileWith(t, "f1", 1, func(_ int, c *canon.Request) {
		c.ToolsOffered = canon.Marshal(tools)
	}))
	if _, _, err := List(ctx(t), db, s, ""); err != nil {
		t.Fatal(err)
	}
	loadAll(t, db, s)
	var n, longest, joined int
	var size int64
	if err := db.QueryRow(ctx(t), `SELECT jsonb_array_length(l.names), (SELECT max(octet_length(x)) FROM jsonb_array_elements_text(l.names) x),
		(SELECT count(*) FROM calls c WHERE c.tools_list = l.hash), octet_length(l.names::text) FROM tool_lists l`).Scan(&n, &longest, &joined, &size); err != nil {
		t.Fatal(err)
	}
	if n == 0 || n > canon.MaxTools || longest > canon.MaxToolNameBytes || joined != 1 || size > 2*canon.MaxToolListBytes {
		t.Fatalf("stored %d names, the longest %d bytes, %d bytes in all; %d calls name it", n, longest, size, joined)
	}
}

// A file that fails each time it's tried is quarantined after MaxAttempts:
// no worker tries it again, /lag leaves it out, and it's counted on /metrics
// (item 1: before, every loader retried every failed file on each pass,
// forever).
func TestAStuckFileIsQuarantined(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	s := process.DirStore{Root: root}
	defer func(d time.Duration) { RetryAfter = d }(RetryAfter)
	RetryAfter = 0                        // tried again at once
	bad := rawKey(time.Now(), "pod-a", 1) // sorts first
	good := rawKey(time.Now().Add(time.Second), "pod-a", 2)
	put(t, root, bad, []byte("not gzip"))
	put(t, root, good, rawFile(t, "good", 1))
	if _, _, err := List(ctx(t), db, s, ""); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= MaxAttempts; i++ {
		if k, err := Load(ctx(t), db, s); k != bad || err == nil {
			t.Fatalf("attempt %d: %s %v, want the bad file's error", i, k, err)
		}
	}
	if k, err := Load(ctx(t), db, s); k != good || err != nil {
		t.Fatalf("after %d attempts: %s %v, want the good file", MaxAttempts, k, err)
	}
	if k, err := Load(ctx(t), db, s); k != "" || err != nil {
		t.Fatalf("then: %s %v, want none", k, err)
	}
	var attempts int
	var quarantined bool
	var lastErr string
	if err := db.QueryRow(ctx(t), "SELECT attempts, quarantined_at IS NOT NULL, coalesce(last_error, '') FROM ingest_files WHERE key = $1",
		bad).Scan(&attempts, &quarantined, &lastErr); err != nil {
		t.Fatal(err)
	}
	if attempts != MaxAttempts || !quarantined || !strings.Contains(lastErr, "member at 0") {
		t.Fatalf("attempts %d, quarantined %v, last error %q", attempts, quarantined, lastErr)
	}
	if n, err := Quarantined(ctx(t), db); n != 1 || err != nil {
		t.Fatalf("Quarantined: %d %v", n, err)
	}
	rec := httptest.NewRecorder()
	Handler(db).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "aintercept_ingest_quarantined_files 1\n") {
		t.Fatalf("/metrics:\n%s", rec.Body)
	}
	// Retention leaves it for an operator: a deleted row would never be listed again.
	if _, err := refresh.Retain(ctx(t), db, 1, time.Now().Add(30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := Quarantined(ctx(t), db); n != 1 || err != nil {
		t.Fatalf("after retention: %d quarantined (%v), want it kept", n, err)
	}
	// An operator requeues it (docs/PIPELINE.md §2.2): it's tried again.
	if _, err := db.Exec(ctx(t), RequeueSQL); err != nil {
		t.Fatal(err)
	}
	if k, err := Load(ctx(t), db, s); k != bad || err == nil {
		t.Fatalf("requeued: %s %v, want the bad file tried again", k, err)
	}
}

// An attempt is counted in its own transaction before the file is read, so
// one that never finishes (the worker OOM-killed decoding it) still counts:
// the file waits Lease, goes to another worker, and after MaxAttempts such
// deaths is quarantined rather than killing every replica in turn (item 2).
func TestAnAttemptThatDiesStillCounts(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	s := process.DirStore{Root: root}
	k := rawKey(time.Now(), "pod-a", 1)
	put(t, root, k, rawFile(t, "f1", 1))
	if _, _, err := List(ctx(t), db, s, ""); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= MaxAttempts; i++ {
		// A worker claims it and dies: nothing it did after the claim commits.
		key, quarantined, err := claim(ctx(t), db)
		if key != k || quarantined || err != nil {
			t.Fatalf("attempt %d: claimed %q (quarantined %v, %v)", i, key, quarantined, err)
		}
		var attempts int
		if err := db.QueryRow(ctx(t), "SELECT attempts FROM ingest_files WHERE key = $1", k).Scan(&attempts); err != nil || attempts != i {
			t.Fatalf("attempt %d: %d attempts counted (%v)", i, attempts, err)
		}
		// Until its lease is past, no other worker takes it.
		if key, err := Load(ctx(t), db, s); key != "" || err != nil {
			t.Fatalf("attempt %d: another worker took %q (%v) within the lease", i, key, err)
		}
		if _, err := db.Exec(ctx(t), "UPDATE ingest_files SET retry_at = now() WHERE key = $1", k); err != nil {
			t.Fatal(err)
		}
	}
	// The next claim quarantines it instead of trying it again.
	if key, err := Load(ctx(t), db, s); key != "" || err != nil {
		t.Fatalf("after %d deaths: loaded %q (%v), want it quarantined", MaxAttempts, key, err)
	}
	if n, err := Quarantined(ctx(t), db); n != 1 || err != nil {
		t.Fatalf("Quarantined: %d %v", n, err)
	}
}

// gatedStore holds each Get until released.
type gatedStore struct {
	process.Store
	entered chan string
	release chan struct{}
}

func (g gatedStore) Get(ctx context.Context, key string) ([]byte, error) {
	g.entered <- key
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Store.Get(ctx, key)
}

// The attempt is committed before the file is read; while one worker reads
// and loads it, no other takes it, even once its lease is past (the load holds
// the file's row); and a load that finishes is one attempt.
func TestAnAttemptIsCountedBeforeTheFileIsRead(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	defer func(d time.Duration) { Lease = d }(Lease)
	Lease = 0 // past at once
	g := gatedStore{Store: process.DirStore{Root: root}, entered: make(chan string, 1), release: make(chan struct{})}
	k := rawKey(time.Now(), "pod-a", 1)
	put(t, root, k, rawFile(t, "f1", 2))
	if _, _, err := List(ctx(t), db, g, ""); err != nil {
		t.Fatal(err)
	}
	type result struct {
		key string
		err error
	}
	done := make(chan result, 1)
	go func() { key, err := Load(ctx(t), db, g); done <- result{key, err} }()
	<-g.entered
	var attempts int
	if err := db.QueryRow(ctx(t), "SELECT attempts FROM ingest_files WHERE key = $1", k).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("while it's read: %d attempts committed (%v), want 1", attempts, err)
	}
	if key, err := Load(ctx(t), db, process.DirStore{Root: root}); key != "" || err != nil {
		t.Fatalf("a second worker took %q (%v) while the first loads it", key, err)
	}
	close(g.release)
	if r := <-done; r.key != k || r.err != nil {
		t.Fatalf("Load: %s %v", r.key, r.err)
	}
	var loaded bool
	if err := db.QueryRow(ctx(t), "SELECT attempts, loaded_at IS NOT NULL FROM ingest_files WHERE key = $1", k).Scan(&attempts, &loaded); err != nil ||
		attempts != 1 || !loaded {
		t.Fatalf("after: %d attempts, loaded %v (%v)", attempts, loaded, err)
	}
}

// Stopping (the worker's context ending, as on SIGTERM) isn't the file's
// fault: the attempt is given back.
func TestAStoppedAttemptIsGivenBack(t *testing.T) {
	db := fresh(t)
	root := t.TempDir()
	g := gatedStore{Store: process.DirStore{Root: root}, entered: make(chan string, 1), release: make(chan struct{})}
	k := rawKey(time.Now(), "pod-a", 1)
	put(t, root, k, rawFile(t, "f1", 1))
	if _, _, err := List(ctx(t), db, g, ""); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithCancel(ctx(t))
	done := make(chan error, 1)
	go func() { _, err := Load(c, db, g); done <- err }()
	<-g.entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a stopped load returned no error")
	}
	var attempts int
	var retry bool
	if err := db.QueryRow(ctx(t), "SELECT attempts, retry_at > now() FROM ingest_files WHERE key = $1", k).Scan(&attempts, &retry); err != nil ||
		attempts != 0 || !retry {
		t.Fatalf("after a stop: %d attempts, waiting %v (%v); want none counted, retried after RetryAfter", attempts, retry, err)
	}
}

// Only what a file itself causes spends its attempts: an outage (Postgres
// down, its disk full, a failover, a timeout, the store failing) never
// quarantines the files the workers touch meanwhile.
func TestOnlyTheFilesOwnFailuresCount(t *testing.T) {
	bg := context.Background()
	stopped, cancel := context.WithCancel(bg)
	cancel()
	pgErr := func(code string) error { return fmt.Errorf("ingest: k: flush: calls: %w", &pgconn.PgError{Code: code}) }
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"corrupt file", bg, fileError{errors.New("raw: member at 0: unexpected EOF")}, true},
		{"over the budget", bg, fileError{records.ErrRawFileTooBig}, true},
		{"missing file", bg, storeError{fmt.Errorf("k: %w", process.ErrNotFound)}, true},
		{"index row too big", bg, pgErr("54000"), true},
		{"bad data", bg, pgErr("22021"), true},
		{"a row twice", bg, pgErr("21000"), true},
		{"store outage", bg, storeError{errors.New("503 slow down")}, false},
		{"disk full", bg, pgErr("53100"), false},
		{"too many connections", bg, pgErr("53300"), false},
		{"failover", bg, pgErr("57P01"), false},
		{"statement timeout", bg, pgErr("57014"), false},
		{"deadlock", bg, pgErr("40P01"), false},
		{"connection lost", bg, errors.New("unexpected EOF"), false},
		{"stopping", stopped, fileError{errors.New("x")}, false},
	}
	for _, c := range cases {
		if got := counts(c.ctx, c.err); got != c.want {
			t.Errorf("%s: counts %v, want %v", c.name, got, c.want)
		}
	}
}
