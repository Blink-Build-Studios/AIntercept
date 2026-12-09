// Package flush writes records to the v9 fact tables (docs/PIPELINE.md §4):
// the calls and who they say made them. Analytics events (a client's
// analytics posts' contents) aren't loaded: they stay in the raw files only.
// a slice of records, collapsed by key in Go, then one transaction with one
// unnest upsert per table, rows sorted by key, and the rollup rows they touch
// marked dirty. Every upsert is keyed and order-free, so re-running a flush,
// or running flushes in any order, gives the same tables.
package flush

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/process"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

const minuteNS = int64(60e9)

// Rows are a flush's records collapsed by key, each table's sorted by key.
type Rows struct {
	Calls              []Call
	Accounts           []Account
	SessionAccounts    []Span // (session, account)
	SessionCredentials []Span // (session, key hash)
	Devices            []Device
	Parents            []Parent
	Dirty              []Dirty
	Verdicts           []Verdict
	Credentials        []Credential
	Lookups            []Lookup
	// Counted are the calls to counted endpoints (events.StatusCounted), by
	// endpoint, credential and day: they get no calls row (§3.5).
	Counted []Counted
	// ResultIDs are the tool call ids whose results the calls carry back
	// (detail's results): a step's exit codes are its session's first result
	// for each of its tool calls, which a later call can carry, so the steps
	// of the calls that made those tool calls are marked dirty too.
	ResultIDs []string
	LastNS    int64 // the newest time in the records
	// Changes are the credentials whose verified owner's account the
	// records change from the stored one (#166): their stored calls are
	// attributed again (reattribute).
	Changes []Change
	// Mismatched is how many of Calls (with an end) are attributed to their
	// credential's verified owner rather than the account they report.
	Mismatched int64
}

// Owner is a credential's stored verified owner (credentials' owner columns,
// verified_ns set): what Collapse attributes the credential's calls to, unless
// the records hold a newer one.
type Owner struct {
	AccountID, OrgID, OrgName, Source string
	Verified                          int64
}

// Change is a credential whose verified owner names another account than the
// stored one: Account, or "" for none (its calls go back to what they report).
type Change struct{ KeyHash, Account string }

// Call is a calls row: the record's request, and what's derived at insert:
// its scope session, its kind, whether it's a model call to a provider
// (canon.IsInference), and the account it's attributed to (#166): its
// credential's verified owner when one is known (Verified), else the account
// it reports (R.PersonID).
type Call struct {
	R           canon.Request
	Scope, Kind string
	Inference   bool
	Account     string
	Verified    bool
	// Raw is the call's member in the raw file being loaded (WriteTx; RawKey
	// "": none).
	RawKey            string
	RawOffset, RawLen int64
}

// Counted is a counted endpoint's calls ended in one raw file (RawKey: WriteTx;
// "" for Write), for one credential on one UTC day: a counted_calls row.
type Counted struct {
	Day                         time.Time
	Endpoint, KeyHash, RawKey   string
	Calls, Errors               int64
	RequestBytes, ResponseBytes int64
	First, Last                 int64
}

// Newest is a value and when it was seen: the newest sighting wins, the
// greater value at the same time. Verified (accounts' email, name and org)
// marks a lookup's value, which outranks every reported one, whatever its
// time (#155).
type Newest struct {
	V        string
	NS       int64
	Verified bool
}

func (n *Newest) offer(v string, ns int64) { n.offerFrom(v, ns, false) }

func (n *Newest) offerFrom(v string, ns int64, verified bool) {
	if v != "" && (n.V == "" || cmp.Or(cmp.Compare(boolInt(verified), boolInt(n.Verified)), cmp.Compare(ns, n.NS), cmp.Compare(v, n.V)) > 0) {
		*n = Newest{v, ns, verified}
	}
}

// Account is an accounts row. Verified is the newest time a provider named
// the account (a credential's owner, from a lookup or its account response;
// 0: never): only then is it more than the traffic's report (#155).
type Account struct {
	ID                       string
	Email, Name, Org, CodexP Newest
	Seen, Verified           int64
}

// Span is a (session, account) or (session, key hash) row: first and last seen.
type Span struct {
	A, B        string
	First, Last int64
}

// Device is an account_devices row.
type Device struct {
	Account, Device string
	Agent, Version  Newest
	First, Last     int64
}

// Parent is a session_edges row: a session and the one it came from.
type Parent struct {
	Child, Parent, Kind string
	First               int64
}

// Verdict is a verdicts row: an Interceptor verdict on a call.
type Verdict struct {
	CallID string
	V      records.Verdict
}

// Credential is a credentials row (handoff §11U): who a credential belongs to,
// and its newest lookup's status. The owner (account, org, source) is the
// newest person or org_only record's, verified at Verified (Owner false:
// none in these records); a failure never erases it. The status is the
// newest record's, whatever it says. At the same time, the greater values win
// (as the upsert decides). First is the earliest record.
type Credential struct {
	KeyHash string
	First   int64

	Owner                             bool
	AccountID, OrgID, OrgName, Source string
	Verified                          int64

	KeyHint, Outcome                               string
	HTTPStatus, Attempts, LastAttempt, NextAttempt int64
	Type, Provider, Host, Client                   string
	ServiceAccount                                 bool
	// TokenKind is the token's (issue #159): the same in every record that
	// names one, so the greatest such, whatever the order.
	TokenKind string
}

// Lookup is a credential_lookups row: one record of a credential (handoff
// §11V: the credential drawer's latest lookups).
type Lookup struct {
	KeyHash, Outcome string
	NS, HTTPStatus   int64
}

// The outcomes that name an owner (identity.OutcomePerson, OutcomeOrgOnly).
const (
	outcomePerson  = "person"
	outcomeOrgOnly = "org_only"
)

// outcomeOf is record s's outcome: a record from before outcomes names an
// account, a person's.
func outcomeOf(s *records.Credential) string {
	if s.Outcome == "" && s.AccountID != "" {
		return outcomePerson
	}
	return s.Outcome
}

// newerOwner reports whether owner record s is newer than c's owner, as the
// upsert decides: by time, then account, org, its name and source.
func (c *Credential) newerOwner(s *records.Credential) bool {
	return !c.Owner || cmp.Or(cmp.Compare(s.NS, c.Verified), cmp.Compare(s.AccountID, c.AccountID), cmp.Compare(s.OrgID, c.OrgID),
		cmp.Compare(s.OrgName, c.OrgName), cmp.Compare(s.Source, c.Source)) > 0
}

// ownerAfter reports whether c's owner is newer than stored owner o, as the
// upsert decides (newerOwner).
func (c *Credential) ownerAfter(o Owner) bool {
	return cmp.Or(cmp.Compare(c.Verified, o.Verified), cmp.Compare(c.AccountID, o.AccountID), cmp.Compare(c.OrgID, o.OrgID),
		cmp.Compare(c.OrgName, o.OrgName), cmp.Compare(c.Source, o.Source)) > 0
}

// newerStatus reports whether record s is newer than c's newest, as the
// upsert decides: by time, then each status value in turn.
func (c *Credential) newerStatus(s *records.Credential) bool {
	return c.LastAttempt == 0 || cmp.Or(cmp.Compare(s.NS, c.LastAttempt), cmp.Compare(outcomeOf(s), c.Outcome),
		cmp.Compare(s.HTTPStatus, c.HTTPStatus), cmp.Compare(s.Attempts, c.Attempts), cmp.Compare(s.NextNS, c.NextAttempt),
		cmp.Compare(s.Type, c.Type), cmp.Compare(s.Provider, c.Provider), cmp.Compare(s.Host, c.Host), cmp.Compare(s.Client, c.Client),
		cmp.Compare(s.KeyHint, c.KeyHint), cmp.Compare(boolInt(s.ServiceAccount), boolInt(c.ServiceAccount))) > 0
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Dirty is a rollup row to recompute (§5.3).
type Dirty struct{ Kind, Key string }

// Collapse merges records by key: an end wins over a start, sightings keep
// the newest value, spans the earliest and latest times. Analytics events are
// skipped (docs/PIPELINE.md §3.2). A call is attributed to the account it
// reports, or to its credential's verified owner when the records name one.
func Collapse(recs []records.Record) Rows { return collapse(recs, nil) }

// collapse is Collapse, with the credentials' stored verified owners: a call
// is attributed to its credential's owner, the stored one or a newer one in
// the records, when that names an account (#166).
func collapse(recs []records.Record, stored map[string]Owner) Rows {
	calls := map[string]*Call{}
	accts := map[string]*Account{}
	sessAccts, sessCreds := map[[2]string]*Span{}, map[[2]string]*Span{}
	devs := map[[2]string]*Device{}
	parents := map[[2]string]*Parent{}
	dirty := map[Dirty]bool{}
	resultIDs := map[string]bool{}
	verdicts := map[string]*Verdict{}
	creds := map[string]*Credential{}
	lookups := map[Lookup]int64{}          // its status, the greatest of the same lookup's
	counted := map[string]*canon.Request{} // a counted endpoint's calls with an end, by call id
	var last int64

	account := func(id string, ns int64) *Account {
		a := accts[id]
		if a == nil {
			a = &Account{ID: id}
			accts[id] = a
		}
		a.Seen = max(a.Seen, ns)
		return a
	}
	span := func(m map[[2]string]*Span, a, b string, ns int64) {
		k := [2]string{a, b}
		if s := m[k]; s != nil {
			s.First, s.Last = min(s.First, ns), max(s.Last, ns)
		} else {
			m[k] = &Span{A: a, B: b, First: ns, Last: ns}
		}
	}
	device := func(acct, dev string, ns int64) *Device {
		k := [2]string{acct, dev}
		d := devs[k]
		if d == nil {
			d = &Device{Account: acct, Device: dev, First: ns, Last: ns}
			devs[k] = d
		}
		d.First, d.Last = min(d.First, ns), max(d.Last, ns)
		return d
	}
	minute := func(kind, id string, ns int64) {
		if id != "" {
			dirty[Dirty{kind, fmt.Sprintf("%s/%d", id, ns-ns%minuteNS)}] = true
		}
	}

	// The credential records first: a call is attributed to its credential's
	// owner, which a record anywhere in the file can name.
	for i := range recs {
		r := &recs[i]
		if r.Kind != records.KindCredential || r.Credential == nil || outcomeOf(r.Credential) == "" {
			continue
		}
		s := r.Credential
		o := outcomeOf(s)
		c := creds[s.KeyHash]
		if c == nil {
			c = &Credential{KeyHash: s.KeyHash, First: s.NS}
			creds[s.KeyHash] = c
		}
		if (o == outcomePerson || o == outcomeOrgOnly) && c.newerOwner(s) {
			c.Owner, c.AccountID, c.OrgID, c.OrgName, c.Source, c.Verified = true, s.AccountID, s.OrgID, s.OrgName, s.Source, s.NS
		}
		if (o == outcomePerson || o == outcomeOrgOnly) && s.AccountID != "" { // the provider named the account
			a := account(s.AccountID, s.NS)
			a.Verified = max(a.Verified, s.NS)
		}
		if c.newerStatus(s) {
			c.KeyHint, c.Outcome, c.HTTPStatus, c.Attempts, c.LastAttempt, c.NextAttempt = s.KeyHint, o, s.HTTPStatus, s.Attempts, s.NS, s.NextNS
			c.Type, c.Provider, c.Host, c.Client, c.ServiceAccount = s.Type, s.Provider, s.Host, s.Client, s.ServiceAccount
		}
		c.TokenKind = max(c.TokenKind, s.TokenKind)
		lookups[Lookup{KeyHash: s.KeyHash, Outcome: o, NS: s.NS}] = max(lookups[Lookup{KeyHash: s.KeyHash, Outcome: o, NS: s.NS}], s.HTTPStatus)
		c.First = min(c.First, s.NS)
		last = max(last, s.NS)
	}
	// Each credential's verified owner's account: the stored owner, or the
	// records' when it's newer (a change to the stored calls when it names
	// another account).
	owners := map[string]string{}
	for k, o := range stored {
		if o.AccountID != "" {
			owners[k] = o.AccountID
		}
	}
	var changes []Change
	for k, c := range creds {
		o, ok := stored[k]
		if !c.Owner || ok && !c.ownerAfter(o) {
			continue
		}
		if c.AccountID != o.AccountID {
			changes = append(changes, Change{KeyHash: k, Account: c.AccountID})
		}
		delete(owners, k)
		if c.AccountID != "" {
			owners[k] = c.AccountID
		}
	}

	for i := range recs {
		r := &recs[i]
		switch {
		case r.Kind == records.KindVerdict && r.Verdict != nil:
			verdicts[fmt.Sprintf("%s\x00%020d", r.CallID, r.Verdict.Seq)] = &Verdict{CallID: r.CallID, V: *r.Verdict}
			last = max(last, r.Verdict.NS)

		case r.Kind == records.KindAccount && r.Account != nil:
			s := r.Account
			a := account(s.AccountID, s.NS)
			a.Email.offerFrom(s.Email, s.NS, s.Verified)
			a.Name.offerFrom(s.Name, s.NS, s.Verified)
			a.Org.offerFrom(s.Org, s.NS, s.Verified)
			if s.Verified {
				a.Verified = max(a.Verified, s.NS)
			}
			last = max(last, s.NS)

		case r.Kind == records.KindCredential:
			// Read first, above: the calls are attributed by them.

		case r.Kind == records.KindClientEvent:
			// An analytics event: in the raw files only (§3.2).

		case r.Call != nil && events.Counted(r.Call.Host, r.Call.Method, r.Call.Path):
			// Only counted (§3.5): no calls row, no rollup marks. A call counts
			// once, at its end; its start (in this file or another) adds nothing.
			c := r.Call
			if c.EndNS != 0 && !c.Synthetic {
				if cur := counted[c.CallID]; cur == nil || c.EndNS > cur.EndNS {
					counted[c.CallID] = c
				}
			}
			last = max(last, c.StartNS, c.EndNS)

		case r.Call != nil:
			c := r.Call
			// kind: the Requests tab's channel (the endpoint catalog, events/endpoints.json).
			row := &Call{R: *c, Scope: c.SessionID, Kind: process.RequestKind(c.Host, c.Method, c.Path), Inference: canon.IsInference(c),
				Account: c.PersonID}
			acct := c.PersonID // the account it's attributed to (#166)
			if o, ok := owners[c.KeyHash]; ok && c.KeyHash != "" {
				acct, row.Account, row.Verified = o, o, true
			}
			if cur := calls[c.CallID]; cur == nil {
				calls[c.CallID] = row
			} else if c.EndNS != 0 && (cur.R.EndNS == 0 || c.EndNS > cur.R.EndNS) {
				if row.R.StartNS == 0 {
					row.R.StartNS = cur.R.StartNS
				}
				calls[c.CallID] = row
			}
			at := c.StartNS
			if at == 0 {
				at = c.EndNS
			}
			last = max(last, at, c.EndNS)
			minute("minute", c.SessionID, at)
			if !c.Synthetic { // the credential rollups count every call but a probe (refresh: credMinute)
				dirty[Dirty{"cred_minute", fmt.Sprintf("%s/%d", c.KeyHash, at-at%minuteNS)}] = true
			}
			if c.PromptID != "" { // its step (§5.3)
				dirty[Dirty{"step", c.CallID}] = true
			}
			if c.SessionID != "" {
				for _, id := range resultKeys(c.DetailJSON) {
					resultIDs[id] = true
				}
			}
			if !canon.IsModelCall(c) {
				continue
			}
			// A coding agent's model call (the API's agent_calls; process/personmap.go).
			if c.Product == canon.ProductCodex && acct != "" {
				if plan, ok := process.CodexPlanOf(c.ProviderJSON); ok {
					account(acct, at).CodexP.offer(plan, at)
				}
			}
			if c.Product == canon.ProductCodex {
				if kind, parent := process.CodexLineage(c.ExtJSON); parent != "" {
					k := [2]string{c.SessionID, parent}
					if p := parents[k]; p == nil {
						parents[k] = &Parent{Child: c.SessionID, Parent: parent, Kind: kind, First: at}
					} else {
						p.Kind, p.First = min(p.Kind, kind), min(p.First, at)
					}
				}
			}
			if c.HiddenKind != "" { // the cc_calls view: the calls the user sees
				continue
			}
			if acct != "" {
				span(sessAccts, c.SessionID, acct, at)
				if c.DeviceID != "" {
					d := device(acct, c.DeviceID, at)
					d.Agent.offer(c.Product, at)
					d.Version.offer(c.ClientVersion, at)
				}
			}
			if c.KeyHash != "" {
				span(sessCreds, c.SessionID, c.KeyHash, at)
			}
		}
	}

	out := Rows{LastNS: last}
	out.Calls = sortedBy(calls, func(c *Call) string { return c.R.CallID })
	for _, c := range out.Calls {
		if c.R.EndNS != 0 && mismatch(c.R.PersonID, c.Account, c.Verified) {
			out.Mismatched++
		}
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.KeyHash, b.KeyHash) })
	out.Changes = changes
	out.Accounts = sortedBy(accts, func(a *Account) string { return a.ID })
	out.SessionAccounts = sortedBy(sessAccts, func(s *Span) string { return s.A + "\x00" + s.B })
	out.SessionCredentials = sortedBy(sessCreds, func(s *Span) string { return s.A + "\x00" + s.B })
	out.Devices = sortedBy(devs, func(d *Device) string { return d.Account + "\x00" + d.Device })
	out.Parents = sortedBy(parents, func(p *Parent) string { return p.Child + "\x00" + p.Parent })
	out.Credentials = sortedBy(creds, func(c *Credential) string { return c.KeyHash })
	for l, status := range lookups {
		l.HTTPStatus = status
		out.Lookups = append(out.Lookups, l)
	}
	slices.SortFunc(out.Lookups, func(a, b Lookup) int {
		return cmp.Or(cmp.Compare(a.KeyHash, b.KeyHash), cmp.Compare(a.NS, b.NS), cmp.Compare(a.Outcome, b.Outcome))
	})
	out.Verdicts = sortedBy(verdicts, func(v *Verdict) string { return fmt.Sprintf("%s\x00%020d", v.CallID, v.V.Seq) })
	for d := range dirty {
		out.Dirty = append(out.Dirty, d)
	}
	slices.SortFunc(out.Dirty, func(a, b Dirty) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key)) })
	for id := range resultIDs {
		out.ResultIDs = append(out.ResultIDs, id)
	}
	slices.Sort(out.ResultIDs)
	out.Counted = countCalls(counted)
	return out
}

// countCalls totals a flush's counted calls by endpoint, credential and day.
func countCalls(calls map[string]*canon.Request) []Counted {
	by := map[string]*Counted{}
	for _, c := range calls {
		day := time.Unix(0, c.EndNS).UTC().Truncate(24 * time.Hour)
		ep := events.LookupEndpoint(c.Host, c.Method, c.Path).ID
		k := day.Format(time.DateOnly) + "\x00" + ep + "\x00" + c.KeyHash
		n := by[k]
		if n == nil {
			n = &Counted{Day: day, Endpoint: ep, KeyHash: c.KeyHash, First: c.EndNS, Last: c.EndNS}
			by[k] = n
		}
		n.Calls++
		if c.Status == 0 || c.Status >= 400 || c.Error != "" {
			n.Errors++
		}
		n.RequestBytes += c.RequestBytes
		n.ResponseBytes += c.ResponseBytes
		n.First, n.Last = min(n.First, c.EndNS), max(n.Last, c.EndNS)
	}
	return sortedBy(by, func(c *Counted) string {
		return c.Day.Format(time.DateOnly) + "\x00" + c.Endpoint + "\x00" + c.KeyHash
	})
}

func sortedBy[K comparable, T any](m map[K]*T, key func(*T) string) []T {
	out := make([]T, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	slices.SortFunc(out, func(a, b T) int { return strings.Compare(key(&a), key(&b)) })
	return out
}

// resultKeys is the tool call ids a call's recorded detail carries results
// for (events.CallDetail's results), in no order; none for a detail without
// them.
func resultKeys(detail string) []string {
	if !strings.Contains(detail, `"results"`) {
		return nil
	}
	var d struct {
		Results map[string]json.RawMessage `json:"results"`
	}
	if json.Unmarshal([]byte(detail), &d) != nil {
		return nil
	}
	out := make([]string, 0, len(d.Results))
	for id := range d.Results {
		out = append(out, id)
	}
	return out
}
