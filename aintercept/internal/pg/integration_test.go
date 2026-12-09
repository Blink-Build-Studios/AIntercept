package pg_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg/pgtest"
)

// Postgres integration (docs/PIPELINE.md, Testing): on the test server, each
// test in its own fresh database.

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return c
}

func open(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	p, err := pg.Open(ctx(t), dsn, 4)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func applied(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p := open(t, pgtest.Fresh(t))
	if err := pg.Apply(ctx(t), p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return p
}

func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestSchemaAppliesOnce(t *testing.T) {
	p := open(t, pgtest.Fresh(t))
	c := ctx(t)
	if err := pg.Check(c, p); !errors.Is(err, pg.ErrNoSchema) {
		t.Fatalf("check before: %v", err)
	}
	// Workers starting together: one applies each migration, the rest find it applied.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = pg.Apply(c, p) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if got := versions(t, p); got != versionList(pg.Latest) {
		t.Fatalf("goose_db_version %s, want %s", got, versionList(pg.Latest))
	}
	if err := pg.Check(c, p); err != nil {
		t.Fatalf("check after: %v", err)
	}
	// The schema's tables, and nothing else.
	var tables []string
	if err := p.QueryRow(c, "SELECT array_agg(tablename::text ORDER BY tablename) FROM pg_tables WHERE schemaname = current_schema()").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tables, " "); got != strings.Join(schemaTables(t), " ") {
		t.Errorf("tables %s, want %s", got, strings.Join(schemaTables(t), " "))
	}
}

// schemaTables is the tables schema.sql creates (goose's among them), sorted.
func schemaTables(t *testing.T) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^CREATE TABLE (\w+)`).FindAllStringSubmatch(schemaSQL(t), -1) {
		out = append(out, m[1])
	}
	sort.Strings(out)
	return out
}

// legacy makes p's database one from before migrations: no goose table, and a
// schema's hash in schema_version (which this build's chain drops past version 1).
func legacy(t *testing.T, p *pgxpool.Pool, hash string) {
	t.Helper()
	for _, sql := range []string{"DROP TABLE goose_db_version", "CREATE TABLE IF NOT EXISTS schema_version (hash text NOT NULL)",
		"DELETE FROM schema_version"} {
		if _, err := p.Exec(ctx(t), sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Exec(ctx(t), "INSERT INTO schema_version (hash) VALUES ($1)", hash); err != nil {
		t.Fatal(err)
	}
}

// A database from before migrations at another hash than v0.6.2's: the chain
// can't reach it, so with the reset off the worker refuses to start.
func TestAnUnreachableSchemaRefusesToStart(t *testing.T) {
	p := applied(t)
	c := ctx(t)
	legacy(t, p, "an older build")
	if err := pg.Apply(c, p); !errors.Is(err, pg.ErrSchemaMismatch) {
		t.Errorf("apply: %v, want ErrSchemaMismatch", err)
	}
	if err := pg.Check(c, p); !errors.Is(err, pg.ErrSchemaMismatch) {
		t.Errorf("check: %v, want ErrSchemaMismatch", err)
	}
}

// A database the chain can't reach, with WORKER_SCHEMA_RESET on (the escape
// hatch): the new workers drop the old schema and its data and apply theirs,
// once however many start together, with the grants logins.sql gives;
// ingest_files is empty, so the lister reloads every raw file. With the
// setting off the worker refuses.
func TestResetReplacesAnUnreachableSchema(t *testing.T) {
	admin := pgtest.Fresh(t)
	c := ctx(t)
	conn, err := pgx.Connect(c, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(c)
	if err := pg.CreateLogins(c, conn, "worker pw", "api pw"); err != nil {
		t.Fatalf("logins: %v", err)
	}
	worker := open(t, pgtest.WithUser(t, admin, pg.WorkerLogin, "worker pw"))
	if a, err := pg.Migrate(c, worker, pg.Migrations, true); err != nil || a.Reset {
		t.Fatalf("first start: %+v, %v", a, err)
	}
	for _, sql := range []string{
		"INSERT INTO ingest_files (key, listed_at, loaded_at) VALUES ('raw/a.ndjson.gz', now(), now())",
		"INSERT INTO ingest_pods (incarnation) VALUES ('pod-1')",
		"CREATE TABLE only_in_the_old_schema (x int)",
	} {
		if _, err := worker.Exec(c, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	legacy(t, worker, "an older build")
	if _, err := pg.Migrate(c, worker, pg.Migrations, false); !errors.Is(err, pg.ErrSchemaMismatch) {
		t.Fatalf("WORKER_SCHEMA_RESET=false: %v, want ErrSchemaMismatch", err)
	}
	var wg sync.WaitGroup
	resets, errs := make([]bool, 4), make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := pg.Migrate(c, worker, pg.Migrations, true)
			resets[i], errs[i] = a.Reset, err
		}()
	}
	wg.Wait()
	n := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if resets[i] {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d workers reset the database, want 1", n)
	}
	if err := pg.Check(c, worker); err != nil {
		t.Fatalf("after the reset: %v", err)
	}
	var files, pods int
	var old *string
	if err := worker.QueryRow(c, "SELECT (SELECT count(*) FROM ingest_files), (SELECT count(*) FROM ingest_pods), to_regclass('only_in_the_old_schema')::text").Scan(&files, &pods, &old); err != nil {
		t.Fatal(err)
	}
	if files != 0 || pods != 0 || old != nil {
		t.Errorf("after the reset: %d ingest_files, %d ingest_pods, old table %v; want an empty database", files, pods, old)
	}
	var tables []string
	if err := worker.QueryRow(c, "SELECT array_agg(tablename::text ORDER BY tablename) FROM pg_tables WHERE schemaname = 'public'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tables, " "); got != strings.Join(schemaTables(t), " ") {
		t.Errorf("tables %s, want %s", got, strings.Join(schemaTables(t), " "))
	}
	var owner string
	if err := worker.QueryRow(c, "SELECT nspowner::regrole::text FROM pg_namespace WHERE nspname = 'public'").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != pg.WorkerLogin {
		t.Errorf("public is owned by %s, want %s", owner, pg.WorkerLogin)
	}
	if _, err := worker.Exec(c, "INSERT INTO ingest_pods (incarnation) VALUES ('pod-2')"); err != nil {
		t.Errorf("the worker writes: %v", err)
	}
	api := open(t, pgtest.WithUser(t, admin, pg.APILogin, "api pw"))
	if err := pg.Check(c, api); err != nil {
		t.Errorf("the API checks the schema: %v", err)
	}
	for _, tb := range schemaTables(t) {
		if _, err := api.Exec(c, "SELECT * FROM "+tb+" LIMIT 1"); err != nil {
			t.Errorf("the API reads %s: %v", tb, err)
		}
	}
	if _, err := api.Exec(c, "INSERT INTO ingest_pods (incarnation) VALUES ('pod-3')"); sqlState(err) != "42501" {
		t.Errorf("the API wrote: %v", err)
	}
	if _, err := api.Exec(c, "CREATE TABLE x (y int)"); sqlState(err) != "42501" {
		t.Errorf("the API created a table: %v", err)
	}
}

// A database that isn't one of ours (tables, no schema_version) is never reset.
func TestResetRefusesAForeignDatabase(t *testing.T) {
	p := open(t, pgtest.Fresh(t))
	c := ctx(t)
	if _, err := p.Exec(c, "CREATE TABLE something_else (x int)"); err != nil {
		t.Fatal(err)
	}
	if a, err := pg.Migrate(c, p, pg.Migrations, true); a.Reset || !errors.Is(err, pg.ErrNotEmpty) {
		t.Fatalf("%+v, %v; want ErrNotEmpty", a, err)
	}
	var reg *string
	if err := p.QueryRow(c, "SELECT to_regclass('something_else')::text").Scan(&reg); err != nil || reg == nil {
		t.Errorf("the foreign table is gone: %v", err)
	}
}

func TestApplyNeedsAnEmptyDatabase(t *testing.T) {
	p := open(t, pgtest.Fresh(t))
	c := ctx(t)
	if _, err := p.Exec(c, "CREATE TABLE something_else (x int)"); err != nil {
		t.Fatal(err)
	}
	if err := pg.Apply(c, p); !errors.Is(err, pg.ErrNotEmpty) {
		t.Fatalf("apply: %v, want ErrNotEmpty", err)
	}
}

func TestSanitizedTextIsStorable(t *testing.T) {
	// Why canon cleans what it does: Postgres text refuses NUL, and an index
	// entry over about 2.7 KB fails the insert. The cleaned values store.
	p := applied(t)
	c := ctx(t)
	insert := func(callID, path string) error {
		_, err := p.Exec(c, "INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, path) VALUES ($1, $1, 'model', false, false, $2)", callID, path)
		return err
	}
	if err := insert("c1", "/v1/messages\x00"); err == nil {
		t.Error("text with NUL was stored")
	}
	if err := insert("c1", canon.CleanText("/v1/messages\x00")); err != nil {
		t.Errorf("cleaned text: %v", err)
	}
	b := make([]byte, 6<<10)
	rand.Read(b)
	huge := base64.StdEncoding.EncodeToString(b) // incompressible, ~8 KB
	if err := insert("c2", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(c, "UPDATE calls SET call_id = $1 WHERE call_id = 'c2'", huge); err == nil {
		t.Error("an 8 KB indexed id was stored")
	}
	if err := insert(canon.CleanID(huge), ""); err != nil {
		t.Errorf("the capped id: %v", err)
	}
	var got string
	if err := p.QueryRow(c, "SELECT path FROM calls WHERE call_id = 'c1'").Scan(&got); err != nil || got != "/v1/messages\uFFFD" {
		t.Errorf("read back %q, %v", got, err)
	}
}

// TestLongTextIsNeverIndexed: canon caps a call's path and error and a
// verdict's reason at MaxLongTextBytes, over what a btree entry beside other
// columns can hold, because no index holds them. An index that did would let
// one long value roll back its raw file again (docs/PIPELINE.md §3.1).
func TestLongTextIsNeverIndexed(t *testing.T) {
	p := applied(t)
	var found []string
	rows, err := p.Query(ctx(t), `SELECT pg_get_indexdef(i.indexrelid) FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid
		WHERE c.relname IN ('calls', 'verdicts')
		  AND (pg_get_indexdef(i.indexrelid) ~ '\m(path|error|reason)\M')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		found = append(found, d)
	}
	if rows.Err() != nil || len(found) > 0 {
		t.Fatalf("indexes on a long text column (%v): %v", rows.Err(), found)
	}
}

func TestCollationIsCodePointOrder(t *testing.T) {
	// The built-in C.UTF-8 locale sorts by code point, which is UTF-8 byte
	// order: Go's and Python's, so min(name) and ORDER BY agree everywhere.
	p := applied(t)
	c := ctx(t)
	var provider, locale string
	if err := p.QueryRow(c, "SELECT datlocprovider::text, datlocale FROM pg_database WHERE datname = current_database()").Scan(&provider, &locale); err != nil {
		t.Fatal(err)
	}
	if provider != "b" || locale != "C.UTF-8" {
		t.Fatalf("the database's locale is %s/%s, want the built-in C.UTF-8", provider, locale)
	}
	words := []string{"b", "B", "a", "_", "a b", "ab", "é", "e\u0301", "z", "Z", "ä", "ß", "ss", "İ", "i", "日本", "日", "\uFFFD",
		"\U0001F600", "\uFFEE", "", " ", "-", "a-b", "a_b", "aB", "Ab", "sha256:ff", "s:1", "s:10", "s:2", "\u00a0", "\t"}
	var got []string
	if err := p.QueryRow(c, "SELECT array_agg(w ORDER BY w) FROM unnest($1::text[]) w", words).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := append([]string(nil), words...)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("ORDER BY:\n got %q\nwant %q", got, want)
	}
	var lo, hi string
	if err := p.QueryRow(c, "SELECT min(w), max(w) FROM unnest($1::text[]) w", words).Scan(&lo, &hi); err != nil || lo != want[0] || hi != want[len(want)-1] {
		t.Errorf("min %q max %q, want %q %q (%v)", lo, hi, want[0], want[len(want)-1], err)
	}
	// lower() is Unicode's simple case mapping.
	var l string
	if err := p.QueryRow(c, "SELECT lower('ÀÉ İ Σ ẞ ǅ ABC')").Scan(&l); err != nil || l != "àé i σ ß ǆ abc" {
		t.Errorf("lower: %q, %v", l, err)
	}
}

// logins.sql as a managed Postgres's admin (RDS, Cloud SQL): not a superuser,
// only CREATEDB and CREATEROLE, connected to a database it created, as
// docs/PRODUCTION.md §5b2 has the operator do. Since Postgres 16 a CREATEROLE
// role that creates a role gets only ADMIN on it, not SET, and handing the
// database and the public schema to aintercept_worker needs SET; logins.sql
// grants it first.
func TestLoginsAsManagedAdmin(t *testing.T) {
	super := pgtest.Fresh(t)
	c := ctx(t)
	sc, err := pgx.Connect(c, super)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close(c)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	// Hex: an unquoted identifier takes only [a-z0-9_] (base64's "-" broke it).
	suffix := hex.EncodeToString(b)
	admin, db := "managed_admin_"+suffix, "managed_db_"+suffix
	// The logins are the cluster's: the first test to run creates them. Here they
	// may already exist, made by the superuser, so give the managed admin what
	// creating them would have (ADMIN, without SET or INHERIT), as on RDS.
	for _, sql := range []string{
		"CREATE ROLE " + admin + " LOGIN PASSWORD 'admin pw' CREATEDB CREATEROLE",
		"DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'aintercept_worker') THEN CREATE ROLE aintercept_worker LOGIN; END IF; " +
			"IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'aintercept_api') THEN CREATE ROLE aintercept_api LOGIN; END IF; END $$",
		"GRANT aintercept_worker, aintercept_api TO " + admin + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE",
	} {
		if _, err := sc.Exec(c, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		cc, err := pgx.Connect(c, super)
		if err != nil {
			return
		}
		defer cc.Close(c)
		_, _ = cc.Exec(c, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = cc.Exec(c, "DROP ROLE IF EXISTS "+admin)
	})

	ac, err := pgx.Connect(c, pgtest.WithUser(t, super, admin, "admin pw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ac.Exec(c, "CREATE DATABASE "+db+" LOCALE_PROVIDER builtin BUILTIN_LOCALE 'C.UTF-8' TEMPLATE template0"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	ac.Close(c)
	adminDSN := pgtest.WithDatabase(t, pgtest.WithUser(t, super, admin, "admin pw"), db)
	conn, err := pgx.Connect(c, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(c)
	if err := pg.CreateLogins(c, conn, "worker pw", "api pw"); err != nil {
		t.Fatalf("logins as the managed admin: %v", err)
	}
	if err := pg.CreateLogins(c, conn, "worker pw", "api pw"); err != nil {
		t.Fatalf("logins again: %v", err)
	}
	var owner string
	if err := conn.QueryRow(c, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = current_database()").Scan(&owner); err != nil || owner != pg.WorkerLogin {
		t.Fatalf("database owner %q (%v), want %s", owner, err, pg.WorkerLogin)
	}
	worker := open(t, pgtest.WithDatabase(t, pgtest.WithUser(t, super, pg.WorkerLogin, "worker pw"), db))
	if err := pg.Apply(c, worker); err != nil {
		t.Fatalf("the worker applies the schema: %v", err)
	}
}

func TestLogins(t *testing.T) {
	admin := pgtest.Fresh(t)
	c := ctx(t)
	conn, err := pgx.Connect(c, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(c)
	if err := pg.CreateLogins(c, conn, "worker pw", "api pw"); err != nil {
		t.Fatalf("logins: %v", err)
	}
	if err := pg.CreateLogins(c, conn, "worker pw", "api pw"); err != nil {
		t.Fatalf("logins again: %v", err)
	}
	// Every DSN carries the keepalives (§6); pgx would send unknown parameters to the server.
	ka := "&keepalives_idle=10&keepalives_interval=5&keepalives_count=3&tcp_user_timeout=30000"
	worker := open(t, pgtest.WithUser(t, admin, pg.WorkerLogin, "worker pw")+ka)
	if err := pg.Apply(c, worker); err != nil {
		t.Fatalf("the worker applies the schema: %v", err)
	}
	show := func(p *pgxpool.Pool, setting string) string {
		var v string
		if err := p.QueryRow(c, "SELECT current_setting($1)", setting).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for setting, want := range map[string]string{"idle_in_transaction_session_timeout": "30s", "lock_timeout": "5s", "statement_timeout": "1min"} {
		if got := show(worker, setting); got != want {
			t.Errorf("worker %s = %s, want %s", setting, got, want)
		}
	}
	if _, err := worker.Exec(c, "INSERT INTO ingest_pods (incarnation) VALUES ('pod-1')"); err != nil {
		t.Errorf("the worker writes: %v", err)
	}
	api := open(t, pgtest.WithUser(t, admin, pg.APILogin, "api pw")+ka)
	for setting, want := range map[string]string{"idle_in_transaction_session_timeout": "30s", "statement_timeout": "30s"} {
		if got := show(api, setting); got != want {
			t.Errorf("api %s = %s, want %s", setting, got, want)
		}
	}
	if err := pg.Check(c, api); err != nil {
		t.Errorf("the API checks the schema: %v", err)
	}
	for _, tb := range schemaTables(t) {
		if _, err := api.Exec(c, "SELECT * FROM "+tb+" LIMIT 1"); err != nil {
			t.Errorf("the API reads %s: %v", tb, err)
		}
	}
	if _, err := api.Exec(c, "INSERT INTO ingest_pods (incarnation) VALUES ('pod-2')"); sqlState(err) != "42501" {
		t.Errorf("the API wrote: %v", err)
	}
	if _, err := api.Exec(c, "CREATE TABLE x (y int)"); sqlState(err) != "42501" {
		t.Errorf("the API created a table: %v", err)
	}
}
