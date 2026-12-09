package refresh

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/flush"
)

// HousekeepingLock is the housekeeping's advisory lock (§5.5): "aintercept"
// in ASCII, then a number (the listing's is …0020).
const HousekeepingLock int64 = 0x61696e7465720021

// How long a call may wait for its end, in data time, before the sweep closes
// it: the old engine's (expire.go ExpireAfter, ExpireAfterWS, in git history).
const (
	SweepAfter   = 6 * time.Hour
	SweepAfterWS = 7 * 24 * time.Hour
)

// batch is the most rows one sweep or retention statement touches.
const batch = 5000

// sweep closes up to batch open calls whose wait has passed in data time (the
// newest record any pod sent, ingest_pods), as the old engine did:
// end_ns is the start plus the wait, swept is set (a real end still replaces
// it: flush), and the rollup rows the call counts in are marked dirty as a
// flush of it would mark them.
var sweepSQL = fmt.Sprintf(`WITH clock AS (SELECT max(last_ns) AS ns FROM ingest_pods),
due AS (
	SELECT c.call_id FROM calls c, clock
	WHERE c.end_ns IS NULL AND (c.transport IS DISTINCT FROM 'websocket' AND c.start_ns < clock.ns - $1
	                            OR c.transport = 'websocket' AND c.start_ns < clock.ns - $2)
	ORDER BY c.start_ns LIMIT $3 FOR UPDATE SKIP LOCKED),
swept AS (
	UPDATE calls c SET swept = true,
		end_ns = c.start_ns + CASE WHEN c.transport = 'websocket' THEN $2 ELSE $1 END
	FROM due WHERE c.call_id = due.call_id AND c.end_ns IS NULL
	RETURNING c.*),
marks AS (
	SELECT 'minute' AS kind, c.session_id || '/' || (c.start_ns - c.start_ns %% %[1]d) AS key FROM swept c
	WHERE c.session_id IS NOT NULL
	UNION SELECT 'minute', c.scope_session_id || '/' || (c.start_ns - c.start_ns %% %[1]d) FROM swept c
	WHERE c.scope_session_id IS NOT NULL
	UNION SELECT 'cred_minute', coalesce(c.key_hash, '') || '/' || (c.start_ns - c.start_ns %% %[1]d) FROM swept c
	WHERE NOT c.synthetic
	UNION SELECT 'step', c.call_id FROM swept c WHERE c.prompt_id IS NOT NULL),
marked AS (
	INSERT INTO dirty (kind, key) SELECT kind, key FROM marks ORDER BY kind, key
	ON CONFLICT (kind, key) DO UPDATE SET seq = excluded.seq RETURNING 1)
SELECT (SELECT count(*) FROM swept), (SELECT count(*) FROM marked)`, minuteNS)

// Sweep closes every open call whose wait has passed in data time, a batch
// at a time. It returns how many it closed.
func Sweep(ctx context.Context, db *pgxpool.Pool) (int64, error) {
	var total int64
	for {
		var n, marked int64
		if err := db.QueryRow(ctx, sweepSQL, int64(SweepAfter), int64(SweepAfterWS), batch).Scan(&n, &marked); err != nil {
			return total, err
		}
		total += n
		if n < batch {
			return total, nil
		}
	}
}

// retained are the tables retention trims, each with what makes a row old ($1:
// the cutoff, ns): the facts by their time and the
// rollups by theirs. The cutoff is a whole hour, so a rollup row goes exactly
// when all its facts have. A credential goes when its newest record, an
// owner's or an attempt's, is before the cutoff; the other identity rows (accounts, sessions' accounts and
// credentials, devices, parents) are a handful per person and stay. A tool
// list goes when the newest call that carried it is before the cutoff (its
// last_ns, which lags by up to flush.ToolListEvery: so that much before), by
// its index: no call is read. A raw file's row goes once it was loaded
// before the cutoff; a quarantined one's stays for an operator (it would
// never be listed again).
var retained = []struct{ table, old string }{
	{"calls", "start_ns < $1"},
	{"calls", "start_ns IS NULL AND end_ns < $1"},
	{"session_minutes", "minute_ns < $1"},
	{"session_hours", "hour_ns < $1"},
	{"session_minute_keys", "minute_ns < $1"},
	{"session_keys", "hour_ns < $1"},
	{"cred_minutes", "minute_ns < $1"},
	{"cred_hours", "hour_ns < $1"},
	{"cred_days", "day_ns <= $1 - " + fmt.Sprint(dayNS)}, // whole days before the cut; the day it falls in is recomputed
	{"retired_cred", "minute_ns < $1"},
	{"counted_calls", "last_ns < $1"},
	{"credentials", "greatest(verified_ns, last_attempt_ns) < $1"},
	{"credential_lookups", "ns < $1"},
	{"ingest_files", "loaded_at < to_timestamp($1::bigint / 1e9)"},
	{"tool_lists", fmt.Sprintf("last_ns < $1 - %d", flush.ToolListEvery.Nanoseconds())},
}

// Retain deletes the facts older than days before now (from the start of
// that hour), and their rollup rows, a batch per statement. Raw files expire
// by the bucket's lifecycle rule on raw/ (§5.5). It returns the rows deleted.
func Retain(ctx context.Context, db *pgxpool.Pool, days int, now time.Time) (int64, error) {
	cut := now.Add(-time.Duration(days) * 24 * time.Hour).Truncate(time.Hour)
	var total int64
	for _, r := range retained {
		for {
			tag, err := db.Exec(ctx, fmt.Sprintf(`DELETE FROM %[1]s WHERE ctid = ANY(ARRAY(
				SELECT ctid FROM %[1]s WHERE %[2]s LIMIT %[3]d))`, r.table, r.old, batch), cut.UnixNano())
			if err != nil {
				return total, fmt.Errorf("retention: %s: %w", r.table, err)
			}
			total += tag.RowsAffected()
			if tag.RowsAffected() < batch {
				break
			}
		}
	}
	// The prompt, session and day rollups that held facts before the cut are
	// recomputed from what's left (a row with nothing left goes), as any
	// refresh is: marked dirty, not deleted here.
	if _, err := db.Exec(ctx, retainMarks, cut.UnixNano()); err != nil {
		return total, fmt.Errorf("retention: marks: %w", err)
	}
	return total, nil
}

// retainMarks marks the prompts, sessions and account days that began before
// the cut ($1), and the credential days it falls in.
const retainMarks = `INSERT INTO dirty (kind, key)
	SELECT kind, key FROM (SELECT 'prompt' AS kind, prompt_id AS key FROM prompts WHERE t_ns < $1
		UNION SELECT 'session', session_id FROM sessions WHERE start_ns < $1
		UNION SELECT 'account_day', account_id || '/' || day_ns FROM account_days WHERE day_ns < $1
		UNION SELECT 'cred_day', key_hash || '/' || day_ns FROM cred_days WHERE day_ns < $1) m
	ORDER BY kind, key
	ON CONFLICT (kind, key) DO UPDATE SET seq = excluded.seq`

// DefaultChatterKinds are the channels (calls.kind, the endpoint catalog's
// channel) chatter retention retires by default: what a client sends about
// itself (telemetry, session pings, settings, catalogs), never a model call.
// Not session_events (what a session does and says) or content (what leaves
// the device: artifacts, uploads): what's recorded about them stays listed.
var DefaultChatterKinds = []string{
	"analytics", "session", "config", "catalog", "metrics", "flags", "usage", "infra",
}

// RetireBudget is how long one run of chatter retention may take: the first
// run after it's turned on has the whole window to retire, and the sweep
// waits on the same lock. What's left goes on the next run.
var RetireBudget = 5 * time.Minute

// retireSQL retires up to batch of one channel's ($1) chatter calls that
// started before the cut ($2), in one transaction (§5.5): each is deleted, and
// what the delete returned (the row as it is now, should a flush have updated
// it meanwhile: counting what was selected instead could count a row the
// delete then missed) has its credential cell (credCells, as the refresh
// counts it) added to retired_cred and its credential minute marked dirty
// (its stored count drops and its retired count rises by as much).
//
// A chatter call is one that no session-scoped rollup or page reads: no
// scope session (the session Requests tab's rows), no prompt, not a model
// call, not a probe, not Codex's (the Codex session tab lists its sessionless calls), and
// complete: started, ended and not swept, so no record of it can still come
// (a record for a deleted call would be a new row, counted again).
var retireSQL = fmt.Sprintf(`WITH v AS (
	DELETE FROM calls WHERE call_id IN (
		SELECT c.call_id FROM calls c
		WHERE c.kind = $1 AND c.start_ns < $2 AND c.end_ns IS NOT NULL AND NOT c.swept AND NOT c.synthetic
		  AND c.scope_session_id IS NULL AND c.prompt_id IS NULL AND c.source IS DISTINCT FROM 'codex' AND NOT %[2]s
		LIMIT %[3]d FOR UPDATE SKIP LOCKED)
	RETURNING *),
retired AS (
	INSERT INTO retired_cred AS x (key_hash, minute_ns, kind, hidden, agent, agent_call, provider, n, n_tx, inference, first_ns, last_ns)
	SELECT coalesce(c.key_hash, ''), c.start_ns - c.start_ns %% %[1]d, %[4]s
	FROM v c GROUP BY 1, 2, 3, 4, 5, 6, 7
	ON CONFLICT (key_hash, minute_ns, kind, hidden, agent, agent_call, provider) DO UPDATE SET
		n = x.n + excluded.n, n_tx = x.n_tx + excluded.n_tx, inference = x.inference + excluded.inference,
		first_ns = least(x.first_ns, excluded.first_ns), last_ns = greatest(x.last_ns, excluded.last_ns)
	RETURNING 1),
marked AS (
	INSERT INTO dirty (kind, key)
	SELECT DISTINCT 'cred_minute', coalesce(c.key_hash, '') || '/' || (c.start_ns - c.start_ns %% %[1]d) FROM v c ORDER BY 2
	ON CONFLICT (kind, key) DO UPDATE SET seq = excluded.seq RETURNING 1)
SELECT (SELECT count(*) FROM v), (SELECT count(*) FROM retired), (SELECT count(*) FROM marked)`,
	minuteNS, modelCall, batch, credCells)

// RetireChatter deletes the chatter calls (kinds) that started before days
// before now (from the start of that hour), keeping their counts (§5.5), a
// batch per statement, until none is left or budget has passed. It returns
// the calls deleted.
func RetireChatter(ctx context.Context, db *pgxpool.Pool, days int, kinds []string, now time.Time, budget time.Duration) (int64, error) {
	cut := now.Add(-time.Duration(days) * 24 * time.Hour).Truncate(time.Hour)
	start := time.Now()
	var total int64
	// A run that runs out of budget stops in a channel; the next starts at the
	// following one (by the hour), so no channel waits on another's backlog.
	off := int(now.Unix()/3600) % max(len(kinds), 1)
	for i := range kinds {
		k := kinds[(off+i)%len(kinds)]
		for {
			var n, retired, marked int64
			if err := db.QueryRow(ctx, retireSQL, k, cut.UnixNano()).Scan(&n, &retired, &marked); err != nil {
				return total, fmt.Errorf("chatter retention: %s: %w", k, err)
			}
			total += n
			if n < batch {
				break
			}
			if time.Since(start) >= budget {
				return total, nil
			}
		}
	}
	return total, nil
}

// Housekeeper runs the housekeeping on whichever worker holds
// HousekeepingLock: the sweep every SweepEvery and retention every
// RetainEvery (with RetentionDays 0, never), then chatter retention (with
// ChatterDays 0, never).
type Housekeeper struct {
	SweepEvery, RetainEvery time.Duration
	RetentionDays           int
	ChatterDays             int
	ChatterKinds            []string

	swept, retained time.Time
}

// Run does what's due, if this worker gets the lock.
func (h *Housekeeper) Run(ctx context.Context, db *pgxpool.Pool) error {
	now := time.Now()
	sweep := now.Sub(h.swept) >= h.SweepEvery
	retain := (h.RetentionDays > 0 || h.ChatterDays > 0) && now.Sub(h.retained) >= h.RetainEvery
	if !sweep && !retain {
		return nil
	}
	conn, err := db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", HousekeepingLock).Scan(&ok); err != nil || !ok {
		return err
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", HousekeepingLock); err != nil {
			conn.Conn().Close(context.Background()) // a closed session frees its locks
		}
	}()
	if sweep {
		n, err := Sweep(ctx, db)
		if err != nil {
			return fmt.Errorf("sweep: %w", err)
		}
		h.swept = now
		if n > 0 {
			slog.Info("worker: swept open calls", "n", n)
		}
	}
	if retain {
		if h.RetentionDays > 0 {
			n, err := Retain(ctx, db, h.RetentionDays, now)
			if err != nil {
				return err
			}
			if n > 0 {
				slog.Info("worker: retention", "deleted", n)
			}
		}
		if h.ChatterDays > 0 {
			// A failed run (a deadlock with a flush, say) is retried next hour,
			// not every tick: what it committed stays, and the rest waits.
			n, err := RetireChatter(ctx, db, h.ChatterDays, h.ChatterKinds, now, RetireBudget)
			if err != nil {
				slog.Warn("worker: chatter retention", "err", err, "retired", n)
			} else if n > 0 {
				slog.Info("worker: chatter retention", "retired", n)
			}
		}
		h.retained = now
	}
	return nil
}

// Lag is the age of the oldest unloaded file or dirty row of Kinds, whichever
// is older (0: none): what KEDA scales the workers on (§5.5). A quarantined
// file is left out: it waits on an operator, and more workers can't help it.
func Lag(ctx context.Context, db *pgxpool.Pool) (time.Duration, error) {
	var secs float64
	err := db.QueryRow(ctx, `SELECT greatest(0,
		(SELECT extract(epoch FROM now() - min(listed_at)) FROM ingest_files WHERE loaded_at IS NULL AND quarantined_at IS NULL),
		(SELECT extract(epoch FROM now() - min(since)) FROM dirty WHERE kind = ANY($1)))::float8`, Kinds).Scan(&secs)
	if err != nil {
		return 0, err
	}
	return time.Duration(secs * float64(time.Second)).Round(time.Microsecond), nil
}
