package flush

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// Attribution (#166, docs/PIPELINE.md §3.3): a call's account (calls.account_id)
// is its credential's verified owner when a lookup has named one
// (credentials.account_id), else the account it reports; reported_account_id
// keeps the report, account_verified says which.
//
// A credential's calls and its lookups can land in any order, in any files,
// loaded by any workers at once. Two things keep the calls right whatever the
// order:
//   - A flush takes a transaction-scoped advisory lock on each credential it
//     touches before reading the stored owners: shared for its calls, exclusive
//     for a credential a lookup in it names an owner of. So a flush writing a
//     credential's calls and one changing its owner take turns, and whichever
//     goes second sees the first's rows.
//   - A lookup that names another account than the stored owner moves the
//     credential's stored calls (reattribute): through the (key_hash,
//     start_ns) index, one credential's calls, never all history. The session
//     and device rows the moved calls gave the account they leave are
//     recomputed from the calls it still has, and the rollups they feed are
//     marked dirty.

// credLockSeed seeds the hash of a credential's advisory lock key, apart from
// the refresher's prompt locks (hashtextextended(prompt, 0)).
const credLockSeed = 166

const dayNS = 24 * 60 * minuteNS

// lockOwners locks the credentials recs touch (shared for their calls,
// exclusive for those an owner record in recs names an owner of; in one order,
// so flushes never deadlock on them) and returns their stored verified owners.
func lockOwners(ctx context.Context, tx pgx.Tx, recs []records.Record) (map[string]Owner, error) {
	excl := map[string]bool{}
	for i := range recs {
		r := &recs[i]
		switch {
		case r.Kind == records.KindCredential && r.Credential != nil:
			if o := outcomeOf(r.Credential); o == outcomePerson || o == outcomeOrgOnly {
				excl[r.Credential.KeyHash] = true
			}
		case r.Kind == records.KindClientEvent || r.Call == nil || r.Call.KeyHash == "":
		case events.Counted(r.Call.Host, r.Call.Method, r.Call.Path):
		default:
			if _, ok := excl[r.Call.KeyHash]; !ok {
				excl[r.Call.KeyHash] = false
			}
		}
	}
	if len(excl) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(excl))
	for k := range excl {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	modes := make([]bool, len(keys))
	for i, k := range keys {
		modes[i] = excl[k]
	}
	if _, err := tx.Exec(ctx, `SELECT count(CASE WHEN x THEN pg_advisory_xact_lock(h) ELSE pg_advisory_xact_lock_shared(h) END)
		FROM (SELECT hashtextextended(k, $3) AS h, bool_or(x) AS x FROM unnest($1::text[], $2::boolean[]) u(k, x) GROUP BY 1 ORDER BY 1) l`,
		keys, modes, credLockSeed); err != nil {
		return nil, fmt.Errorf("flush: credential locks: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT key_hash, coalesce(account_id, ''), coalesce(org_id, ''), coalesce(org_name, ''), coalesce(source, ''),
		verified_ns FROM credentials WHERE key_hash = ANY($1) AND verified_ns IS NOT NULL`, keys)
	if err != nil {
		return nil, fmt.Errorf("flush: owners: %w", err)
	}
	defer rows.Close()
	out := map[string]Owner{}
	for rows.Next() {
		var k string
		var o Owner
		if err := rows.Scan(&k, &o.AccountID, &o.OrgID, &o.OrgName, &o.Source, &o.Verified); err != nil {
			return nil, fmt.Errorf("flush: owners: %w", err)
		}
		out[k] = o
	}
	return out, rows.Err()
}

// mismatch reports whether a call reporting account reported is attributed
// to another, its credential's verified owner.
func mismatch(reported, account string, verified bool) bool {
	return verified && reported != "" && account != reported
}

// stored is a stored call's values attribution reads.
type stored struct {
	old, account, reported, session, device, source, version string
	at                                                       int64
	ended, visible                                           bool
}

// storedCols are a stored call c's values for scanStored, but its old account.
const storedCols = `coalesce(c.account_id, ''), coalesce(c.reported_account_id, ''), coalesce(c.session_id, ''),
	coalesce(c.device_id, ''), coalesce(c.source, ''), coalesce(c.client_version, ''), coalesce(c.start_ns, c.end_ns, 0),
	c.end_ns IS NOT NULL, c.hidden_kind IS NULL, c.synthetic, coalesce(c.host, ''), coalesce(c.path, ''), coalesce(c.method, ''),
	coalesce(c.ws_turn, 0)`

// scanStored reads storedCols, after dest's own columns: a call is visible
// when it's a visible model call as Collapse decides (canon.IsModelCall, no
// hidden kind), the calls session_accounts and account_devices count.
func scanStored(row pgx.Row, dest ...any) (stored, error) {
	var s stored
	var unhidden bool
	r := canon.Request{}
	err := row.Scan(append(dest, &s.account, &s.reported, &s.session, &s.device, &s.source, &s.version, &s.at, &s.ended, &unhidden,
		&r.Synthetic, &r.Host, &r.Path, &r.Method, &r.WSTurn)...)
	r.SessionID, r.Product = s.session, s.source
	s.visible = unhidden && canon.IsModelCall(&r)
	return s, err
}

// moveSQL attributes credential $1's stored calls to account $2 (NULL: back
// to what each reported), those it changes, returning each as it was
// (its account) and is now (storedCols).
const moveSQL = `UPDATE calls c SET account_id = coalesce($2::text, c.reported_account_id), account_verified = $2::text IS NOT NULL
	FROM (SELECT call_id, account_id FROM calls WHERE key_hash = $1
		AND (account_id IS DISTINCT FROM coalesce($2::text, reported_account_id) OR account_verified <> ($2::text IS NOT NULL))) o
	WHERE c.call_id = o.call_id
	RETURNING coalesce(o.account_id, ''), ` + storedCols

// reattribute moves each changed credential's stored calls to its owner's
// account (or back to what they report), and puts right what they gave the
// accounts they leave and join: session_accounts and account_devices, and
// the rollups those feed, marked dirty (their minutes, so their sessions; the
// accounts' days). It returns how many ended calls now disagree with what
// they report that didn't.
func reattribute(ctx context.Context, tx pgx.Tx, changes []Change) (int64, error) {
	var mismatched int64
	var moved []stored
	for _, ch := range changes {
		rows, err := tx.Query(ctx, moveSQL, ch.KeyHash, str(ch.Account))
		if err != nil {
			return 0, fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			var old string
			s, err := scanStored(rows, &old)
			if err != nil {
				rows.Close()
				return 0, fmt.Errorf("flush: reattribute: %w", err)
			}
			s.old = old
			if s.ended && mismatch(s.reported, s.account, true) && !mismatch(s.reported, old, true) {
				mismatched++
			}
			if old != s.account {
				moved = append(moved, s)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, fmt.Errorf("flush: reattribute: %w", err)
		}
	}
	if len(moved) == 0 {
		return mismatched, nil
	}

	// What the moved calls give the accounts they join, and the pairs of the
	// accounts they leave to recompute, each with its earliest moved call.
	join := Rows{}
	sessAccts, devs := map[[2]string]*Span{}, map[[2]string]*Device{}
	leftSess, leftDevs := map[[2]string]int64{}, map[[2]string]int64{}
	dirty := map[Dirty]bool{}
	leave := func(m map[[2]string]int64, k [2]string, at int64) {
		if t, ok := m[k]; !ok || at < t {
			m[k] = at
		}
	}
	for _, s := range moved {
		if s.session != "" {
			dirty[Dirty{"minute", fmt.Sprintf("%s/%d", s.session, s.at-s.at%minuteNS)}] = true
		}
		if !s.visible {
			continue
		}
		for _, a := range []string{s.old, s.account} {
			if a != "" {
				dirty[Dirty{"account_day", fmt.Sprintf("%s/%d", a, s.at-s.at%dayNS)}] = true
			}
		}
		if s.account != "" {
			addSpan(sessAccts, s.session, s.account, s.at)
			if s.device != "" {
				addDevice(devs, s.account, s.device, s)
			}
		}
		if s.old != "" {
			leave(leftSess, [2]string{s.session, s.old}, s.at)
			if s.device != "" {
				leave(leftDevs, [2]string{s.old, s.device}, s.at)
			}
		}
	}
	if err := recomputeLeft(ctx, tx, leftSess, leftDevs, sessAccts, devs, dirty); err != nil {
		return 0, err
	}
	join.SessionAccounts = sortedBy(sessAccts, func(s *Span) string { return s.A + "\x00" + s.B })
	join.Devices = sortedBy(devs, func(d *Device) string { return d.Account + "\x00" + d.Device })
	for d := range dirty {
		join.Dirty = append(join.Dirty, d)
	}
	slices.SortFunc(join.Dirty, func(a, b Dirty) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key)) })
	return mismatched, join.write(ctx, tx, "")
}

func addSpan(m map[[2]string]*Span, a, b string, ns int64) {
	k := [2]string{a, b}
	if s := m[k]; s != nil {
		s.First, s.Last = min(s.First, ns), max(s.Last, ns)
	} else {
		m[k] = &Span{A: a, B: b, First: ns, Last: ns}
	}
}

func addDevice(m map[[2]string]*Device, acct, dev string, s stored) {
	k := [2]string{acct, dev}
	d := m[k]
	if d == nil {
		d = &Device{Account: acct, Device: dev, First: s.at, Last: s.at}
		m[k] = d
	}
	d.First, d.Last = min(d.First, s.at), max(d.Last, s.at)
	d.Agent.offer(s.source, s.at)
	d.Version.offer(s.version, s.at)
}

// pairs is m's keys, sorted, as two arrays.
func pairs(m map[[2]string]int64) (a, b []string) {
	ks := make([][2]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.SortFunc(ks, func(x, y [2]string) int { return cmp.Or(strings.Compare(x[0], y[0]), strings.Compare(x[1], y[1])) })
	for _, k := range ks {
		a, b = append(a, k[0]), append(b, k[1])
	}
	return a, b
}

// recomputeLeft recomputes the session_accounts and account_devices rows the
// moved calls gave the accounts they left (left*: each pair with its earliest
// moved call) from the visible calls those accounts still have: each row is
// locked, deleted, and its recomputed row added to sessAccts or devs (written
// with the rows the moved calls give the accounts they join). A row whose
// first time is before every call seen for it, moved or left, also stands for
// calls retention deleted: it keeps that time (and, with no call left, its
// last, or that time). The accounts that left a session are marked dirty for
// each day of the session.
func recomputeLeft(ctx context.Context, tx pgx.Tx, leftSess, leftDevs map[[2]string]int64,
	sessAccts map[[2]string]*Span, devs map[[2]string]*Device, dirty map[Dirty]bool) error {
	if len(leftSess) > 0 {
		ss, as := pairs(leftSess)
		was := map[[2]string]*Span{}
		rows, err := tx.Query(ctx, `SELECT session_id, account_id, first_ns, last_ns FROM session_accounts
			WHERE (session_id, account_id) IN (SELECT * FROM unnest($1::text[], $2::text[])) ORDER BY 1, 2 FOR UPDATE`, ss, as)
		if err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			var s Span
			if err := rows.Scan(&s.A, &s.B, &s.First, &s.Last); err != nil {
				rows.Close()
				return fmt.Errorf("flush: reattribute: %w", err)
			}
			was[[2]string{s.A, s.B}] = &s
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		left := map[[2]string]*Span{}
		rows, err = tx.Query(ctx, `SELECT `+storedCols+` FROM unnest($1::text[], $2::text[]) p(s, a)
			JOIN calls c ON c.session_id = p.s AND c.account_id = p.a WHERE c.hidden_kind IS NULL`, ss, as)
		if err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			s, err := scanStored(rows)
			if err != nil {
				rows.Close()
				return fmt.Errorf("flush: reattribute: %w", err)
			}
			if s.visible {
				addSpan(left, s.session, s.account, s.at)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for k, earliest := range leftSess {
			now, w := left[k], was[k]
			if now != nil {
				earliest = min(earliest, now.First)
			}
			if w != nil && w.First < earliest { // calls retention deleted
				if now == nil {
					now = &Span{A: k[0], B: k[1], Last: w.First}
					if w.Last < earliest {
						now.Last = w.Last
					}
				}
				now.First = w.First
			}
			if now != nil {
				addSpan(sessAccts, k[0], k[1], now.First)
				addSpan(sessAccts, k[0], k[1], now.Last)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session_accounts WHERE (session_id, account_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`,
			ss, as); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		rows, err = tx.Query(ctx, `SELECT DISTINCT p.a, h.hour_ns - h.hour_ns % $3 FROM unnest($1::text[], $2::text[]) p(s, a)
			JOIN session_hours h ON h.session_id = p.s`, ss, as, dayNS)
		if err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			var a string
			var day int64
			if err := rows.Scan(&a, &day); err != nil {
				rows.Close()
				return fmt.Errorf("flush: reattribute: %w", err)
			}
			dirty[Dirty{"account_day", fmt.Sprintf("%s/%d", a, day)}] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
	}
	if len(leftDevs) > 0 {
		as, ds := pairs(leftDevs)
		was := map[[2]string]*Device{}
		rows, err := tx.Query(ctx, `SELECT account_id, device_id, coalesce(agent, ''), coalesce(agent_ns, 0), coalesce(version, ''),
			coalesce(version_ns, 0), first_ns, last_ns FROM account_devices
			WHERE (account_id, device_id) IN (SELECT * FROM unnest($1::text[], $2::text[])) ORDER BY 1, 2 FOR UPDATE`, as, ds)
		if err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			var d Device
			if err := rows.Scan(&d.Account, &d.Device, &d.Agent.V, &d.Agent.NS, &d.Version.V, &d.Version.NS, &d.First, &d.Last); err != nil {
				rows.Close()
				return fmt.Errorf("flush: reattribute: %w", err)
			}
			was[[2]string{d.Account, d.Device}] = &d
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		left := map[[2]string]*Device{}
		rows, err = tx.Query(ctx, `SELECT `+storedCols+` FROM unnest($1::text[], $2::text[]) p(a, d)
			JOIN calls c ON c.account_id = p.a AND c.device_id = p.d WHERE c.hidden_kind IS NULL AND c.device_id IS NOT NULL`, as, ds)
		if err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for rows.Next() {
			s, err := scanStored(rows)
			if err != nil {
				rows.Close()
				return fmt.Errorf("flush: reattribute: %w", err)
			}
			if s.visible {
				addDevice(left, s.account, s.device, s)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
		for k, earliest := range leftDevs {
			now, w := left[k], was[k]
			if now != nil {
				earliest = min(earliest, now.First)
			}
			if w != nil && w.First < earliest { // calls retention deleted
				if now == nil {
					now = &Device{Account: k[0], Device: k[1], Last: w.First}
					if w.Last < earliest {
						now.Last = w.Last
					}
				}
				now.First = w.First
				// What it said then, unless a call left says something newer.
				if w.Agent.NS < earliest || now.Agent.V == "" {
					now.Agent.offer(w.Agent.V, w.Agent.NS)
				}
				if w.Version.NS < earliest || now.Version.V == "" {
					now.Version.offer(w.Version.V, w.Version.NS)
				}
			}
			if now == nil {
				continue
			}
			d := devs[k]
			if d == nil {
				devs[k] = now
				continue
			}
			d.First, d.Last = min(d.First, now.First), max(d.Last, now.Last)
			d.Agent.offer(now.Agent.V, now.Agent.NS)
			d.Version.offer(now.Version.V, now.Version.NS)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM account_devices WHERE (account_id, device_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`,
			as, ds); err != nil {
			return fmt.Errorf("flush: reattribute: %w", err)
		}
	}
	return nil
}
