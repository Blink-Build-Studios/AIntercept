// Package ingest is stage 2 of v9's ingest (docs/PIPELINE.md §2.2): the
// workers list the observers' raw files into ingest_files, and load each one
// into the fact tables in one transaction. Postgres does the coordination: an
// advisory lock makes one lister at a time, FOR UPDATE SKIP LOCKED hands each
// file to one loader (its attempt counted first, so a file that can't be
// loaded is quarantined, never retried forever), and every write is a keyed
// upsert, so a file loaded twice changes nothing.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/flush"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/process"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/refresh"
)

// ListLock is the listing's advisory lock ("aintercept" in ASCII, then a
// number; the rollup worker's singletons are …0010 and up).
const ListLock int64 = 0x61696e7465720020

// Lookback is how far before its cursor a listing starts, for files that
// landed late. Files are named by the hour they're uploaded in, so a listing
// reads whole hour folders from the one this falls in.
const Lookback = 5 * time.Minute

// List lists the raw files under prefix that landed since the last listing
// (its cursor: the newest listed_at) less Lookback, and adds the new ones to
// ingest_files. Only one worker lists at a time: ok is false when another
// holds the lock. It returns how many files were new.
func List(ctx context.Context, db *pgxpool.Pool, store process.Store, prefix string) (n int, ok bool, err error) {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return 0, false, err
	}
	defer conn.Release()
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", ListLock).Scan(&ok); err != nil || !ok {
		return 0, false, err
	}
	defer func() {
		if _, uerr := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", ListLock); uerr != nil {
			conn.Conn().Close(context.Background()) // a closed session frees its locks
		}
	}()
	var cursor *time.Time
	if err := conn.QueryRow(ctx, "SELECT max(listed_at) FROM ingest_files").Scan(&cursor); err != nil {
		return 0, true, err
	}
	from := "" // the first hour folder to list, YYYY-MM-DD/HH ("": all)
	if cursor != nil {
		from = cursor.Add(-Lookback).UTC().Format("2006-01-02/15")
	}
	keys, err := listFrom(ctx, store, records.RawPrefix(prefix), from)
	if err != nil {
		return 0, true, err
	}
	if len(keys) == 0 {
		return 0, true, nil
	}
	tag, err := conn.Exec(ctx, `INSERT INTO ingest_files (key, listed_at)
		SELECT k, now() FROM unnest($1::text[]) AS k ORDER BY k ON CONFLICT (key) DO NOTHING`, keys)
	if err != nil {
		return 0, true, err
	}
	return int(tag.RowsAffected()), true, nil
}

// listFrom is every raw file in the hour folders root/<date>/<hour>/ from
// `from` (YYYY-MM-DD/HH) on.
func listFrom(ctx context.Context, store process.Store, root, from string) ([]string, error) {
	days, err := store.ListDirs(ctx, root)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, day := range days {
		d := strings.TrimSuffix(strings.TrimPrefix(day, root), "/")
		if from != "" && d < from[:10] {
			continue
		}
		hours, err := store.ListDirs(ctx, day)
		if err != nil {
			return nil, err
		}
		for _, hour := range hours {
			if h := d + "/" + strings.TrimSuffix(strings.TrimPrefix(hour, day), "/"); from != "" && h < from {
				continue
			}
			objs, err := store.List(ctx, hour)
			if err != nil {
				return nil, err
			}
			for _, o := range objs {
				if _, ok := records.RawPod(o.Key); ok && strings.HasSuffix(o.Key, ".ndjson.gz") {
					keys = append(keys, o.Key)
				}
			}
		}
	}
	return keys, nil
}

// A raw file's attempts (docs/PIPELINE.md §2.2). Each claim counts one, in its
// own transaction before the file is read, so an attempt that never finishes
// (its worker OOM-killed decoding it) still counts. A file whose MaxAttempts
// attempts have all failed is quarantined: no worker claims it again, /lag
// leaves it out, it's counted on /metrics, and it waits for an operator to
// requeue it (RequeueSQL) or delete its row; retention never deletes it.
const MaxAttempts = 5

// RetryAfter is how long a file whose attempt failed waits before it's
// claimed again, so a bad file never holds up the others; Lease is how long a
// claimed file waits when its attempt never finished (a live attempt holds the
// file's row, so no other worker takes it however long it runs).
var (
	RetryAfter = 30 * time.Second
	Lease      = time.Minute
)

// RequeueSQL gives every quarantined file its attempts back: an operator's
// fix, once what kept them out is fixed (docs/PIPELINE.md §2.2).
const RequeueSQL = `UPDATE ingest_files SET attempts = 0, retry_at = NULL, quarantined_at = NULL
	WHERE quarantined_at IS NOT NULL AND loaded_at IS NULL`

// claimSQL claims the first file to load ($1: MaxAttempts, $2: Lease in
// seconds) and counts the attempt, or quarantines it when its attempts are
// spent (the last one never finished).
const claimSQL = `WITH c AS (SELECT key FROM ingest_files
		WHERE loaded_at IS NULL AND quarantined_at IS NULL AND (retry_at IS NULL OR retry_at <= now())
		ORDER BY key LIMIT 1 FOR UPDATE SKIP LOCKED)
	UPDATE ingest_files f SET attempts = f.attempts + CASE WHEN f.attempts < $1 THEN 1 ELSE 0 END,
		retry_at = now() + make_interval(secs => $2),
		quarantined_at = CASE WHEN f.attempts >= $1 THEN now() END
	FROM c WHERE f.key = c.key
	RETURNING f.key, f.quarantined_at IS NOT NULL`

// claim claims one file and commits its attempt: its key ("" for none), and
// whether it was quarantined instead (its attempts were spent).
func claim(ctx context.Context, db *pgxpool.Pool) (key string, quarantined bool, err error) {
	err = db.QueryRow(ctx, claimSQL, MaxAttempts, Lease.Seconds()).Scan(&key, &quarantined)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return key, quarantined, err
}

// LoadOne claims one unloaded file and loads it: its records through the
// flush (docs/PIPELINE.md §4), each completed call's byte range onto its calls
// row, and loaded_at, in one transaction. It returns the file's key, or ""
// when there was none to claim.
func LoadOne(ctx context.Context, db *pgxpool.Pool, store process.Store) (string, error) {
	return Load(ctx, db, store)
}

// Load claims the first file to load, counting the attempt (claim), and loads
// it in one transaction that holds its row. On a failure it returns the
// file's key with the error ("" when none was claimed); the file waits
// RetryAfter, and is quarantined if that was its last attempt.
func Load(ctx context.Context, db *pgxpool.Pool, store process.Store) (string, error) {
	for {
		key, quarantined, err := claim(ctx, db)
		if err != nil || key == "" {
			return "", err
		}
		if quarantined {
			slog.Error("ALARM worker: a raw file is quarantined: its attempts never finished", "key", key, "attempts", MaxAttempts)
			continue
		}
		var st flush.Stats
		err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var unloaded bool
			if err := tx.QueryRow(ctx, "SELECT loaded_at IS NULL FROM ingest_files WHERE key = $1 FOR UPDATE", key).Scan(&unloaded); err != nil || !unloaded {
				return err // loaded meanwhile, by a worker that took it after the lease
			}
			b, err := store.Get(ctx, key)
			if err != nil {
				return storeError{fmt.Errorf("ingest: %s: %w", key, err)}
			}
			st, err = LoadTx(ctx, tx, key, b)
			return err
		})
		if err != nil {
			release(ctx, db, key, err)
		} else {
			mismatched.Add(uint64(st.Mismatched))
		}
		return key, err
	}
}

// storeError is a failure to read a file from the store.
type storeError struct{ error }

func (e storeError) Unwrap() error { return e.error }

// fileError is a raw file that can't be read as one (corrupt, or its records
// over records.RawFileBudget).
type fileError struct{ error }

func (e fileError) Unwrap() error { return e.error }

// counts is whether a failed attempt counts toward quarantine: only what the
// file itself causes, so an outage (of Postgres, its disk, the store) never
// spends the attempts of every file the workers touch meanwhile. It counts: a
// file that can't be read (fileError), a missing one, and Postgres refusing
// its data (classes 21 cardinality, 22 data exception, 23 integrity, 54
// program limit: an index row too big). Given back: everything else, this
// worker stopping, a store or connection failure, a timeout, a full disk,
// a deadlock. An attempt that never finishes counts anyway (its claim did).
func counts(ctx context.Context, err error) bool {
	var se storeError
	var fe fileError
	var pe *pgconn.PgError
	switch {
	case ctx.Err() != nil:
		return false
	case errors.As(err, &fe):
		return true
	case errors.As(err, &se):
		return errors.Is(err, process.ErrNotFound)
	case errors.As(err, &pe):
		switch pe.Code[:2] {
		case "21", "22", "23", "54":
			return true
		}
	}
	return false
}

// release records a failed attempt: its error, its wait, and its attempt
// given back or, when it was the last, the file quarantined.
func release(ctx context.Context, db *pgxpool.Pool, key string, cause error) {
	n := counts(ctx, cause)
	msg := cause.Error()
	if len(msg) > 512 {
		msg = strings.ToValidUTF8(msg[:512], "")
	}
	var quarantined bool
	err := db.QueryRow(context.WithoutCancel(ctx), `UPDATE ingest_files SET last_error = $2,
			attempts = greatest(attempts - CASE WHEN $3 THEN 0 ELSE 1 END, 0),
			retry_at = now() + make_interval(secs => $4),
			quarantined_at = CASE WHEN $3 AND attempts >= $5 THEN now() END
		WHERE key = $1 AND loaded_at IS NULL RETURNING quarantined_at IS NOT NULL`,
		key, msg, n, RetryAfter.Seconds(), MaxAttempts).Scan(&quarantined)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		slog.Warn("worker: recording a failed load", "key", key, "err", err)
	case quarantined:
		slog.Error("ALARM worker: a raw file is quarantined after its attempts failed", "key", key, "attempts", MaxAttempts, "err", msg)
	}
}

// Quarantined is how many raw files are quarantined (/metrics).
func Quarantined(ctx context.Context, db *pgxpool.Pool) (int64, error) {
	var n int64
	err := db.QueryRow(ctx, "SELECT count(*) FROM ingest_files WHERE quarantined_at IS NOT NULL AND loaded_at IS NULL").Scan(&n)
	return n, err
}

// LoadTx writes one raw file's contents in tx (each completed call's row with
// its member's byte range) and marks it loaded. It returns what the flush did
// that /metrics counts once tx commits.
func LoadTx(ctx context.Context, tx pgx.Tx, key string, b []byte) (flush.Stats, error) {
	recs, ranges, err := records.ReadRawFile(b)
	if err != nil {
		return flush.Stats{}, fileError{fmt.Errorf("ingest: %s: %w", key, err)}
	}
	pod, _ := records.RawPod(key)
	st, err := flush.WriteTx(ctx, tx, pod, recs, key, ranges)
	if err != nil {
		return flush.Stats{}, fmt.Errorf("ingest: %s: %w", key, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ingest_files (key, listed_at, loaded_at) VALUES ($1, now(), now())
		ON CONFLICT (key) DO UPDATE SET loaded_at = now(), retry_at = NULL, quarantined_at = NULL`, key); err != nil {
		return flush.Stats{}, fmt.Errorf("ingest: %s: %w", key, err)
	}
	return st, nil
}

// mismatched counts the calls this worker's loads attributed to their
// credential's verified owner rather than the account they report (#166):
// /metrics' aintercept_ingest_account_mismatch_total. Postgres holds them all:
// calls WHERE reported_account_id <> account_id.
var mismatched atomic.Uint64

// Mismatched is how many calls this worker's committed loads attributed away
// from the account they report.
func Mismatched() uint64 { return mismatched.Load() }

// Lag is the age of the oldest unloaded file or dirty rollup row (0: none):
// /lag (docs/PIPELINE.md §5.5, refresh.Lag).
func Lag(ctx context.Context, db *pgxpool.Pool) (time.Duration, error) {
	return refresh.Lag(ctx, db)
}
