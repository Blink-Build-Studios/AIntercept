package identity

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"time"
)

// counters are the cache's, for the observer's /stats. Guarded by Cache.mu.
type counters struct {
	lookups  map[string]uint64            // by result
	resolver map[string]map[string]uint64 // by resolver, then result
	failures []Failure                    // the latest, oldest first
	noRes    map[NoResolver]uint64        // calls, by what's safe to show (Calls zero)
	others   map[string]map[string]uint64 // other credentials recorded, by token kind, then outcome
	lookupMS hist
	waitMS   map[string]*hist // by mode: observe, enforce
	hits     map[string]uint64
	misses   uint64
	mismatch uint64
}

func (s *counters) init() {
	s.lookups = map[string]uint64{}
	s.resolver = map[string]map[string]uint64{}
	s.noRes = map[NoResolver]uint64{}
	s.others = map[string]map[string]uint64{}
	s.waitMS = map[string]*hist{"observe": {}, "enforce": {}}
	s.hits = map[string]uint64{}
}

// maxRecentFailures bounds the failed lookups /stats keeps.
const maxRecentFailures = 50

// Failure is a failed lookup, with only what's safe to show: which resolver,
// how it failed, the credential's hint, the client and the request's first
// two path segments (never its ids).
type Failure struct {
	Resolver string `json:"resolver"`
	Result   string `json:"result"`
	Status   int    `json:"status,omitempty"`
	KeyHint  string `json:"key_hint"`
	Client   string `json:"client,omitempty"`
	Route    string `json:"route,omitempty"`
	At       string `json:"at"`
}

// maxNoResolver bounds the kinds of credential without a resolver /stats
// counts.
const maxNoResolver = 200

// NoResolver is a kind of credential no resolver takes, with only what's
// safe to show: the host, the token's type marker (tokenKind), the client,
// the request's first two path segments; and how many calls carried one.
type NoResolver struct {
	Host   string `json:"host"`
	Kind   string `json:"kind"`
	Client string `json:"client,omitempty"`
	Route  string `json:"route,omitempty"`
	Calls  uint64 `json:"calls"`
}

// noResolver counts a call whose credential no resolver takes. Called with
// Cache.mu held.
func (s *counters) noResolver(k NoResolver) {
	if _, ok := s.noRes[k]; ok || len(s.noRes) < maxNoResolver {
		s.noRes[k]++
	}
}

// other counts a credential of type other recorded with outcome, by its
// token kind (issue #159), so a new kind shows up whether or not its lookup
// answers: once per record, that is per credential per pod per cache entry.
// Bounded by maxNoResolver kinds. Called with Cache.mu held.
func (s *counters) other(typ, kind, outcome string) {
	if typ != "other" {
		return
	}
	if kind == "" {
		kind = "none"
	}
	m := s.others[kind]
	if m == nil {
		if len(s.others) >= maxNoResolver {
			return
		}
		m = map[string]uint64{}
		s.others[kind] = m
	}
	m[outcome]++
}

// count counts a lookup's result for its resolver (and, for an answer that
// names only an organization, org_only too). Called with Cache.mu held.
func (s *counters) count(resolver, res string, orgOnly bool) {
	m := s.resolver[resolver]
	if m == nil {
		m = map[string]uint64{}
		s.resolver[resolver] = m
	}
	m[res]++
	if orgOnly {
		m["org_only"]++
	}
}

// note counts a lookup's result for its resolver (count), and keeps it when
// it failed. Called with Cache.mu held.
func (s *counters) note(resolver, res string, orgOnly bool, f Failure) {
	s.count(resolver, res, orgOnly)
	if res == "ok" {
		return
	}
	if len(s.failures) == maxRecentFailures {
		s.failures = append(s.failures[:0], s.failures[1:]...)
	}
	s.failures = append(s.failures, f)
}

// hist counts durations in fixed buckets (ms upper bounds; the last is
// everything above).
type hist [len(histBounds) + 1]uint64

var histBounds = [...]int64{10, 50, 100, 300, 1000, 2000}

func (h *hist) add(d time.Duration) {
	ms := d.Milliseconds()
	for i, b := range histBounds {
		if ms <= b {
			h[i]++
			return
		}
	}
	h[len(histBounds)]++
}

func (h *hist) out() map[string]uint64 {
	m := map[string]uint64{}
	for i, n := range h {
		if n == 0 {
			continue
		}
		k := "inf"
		if i < len(histBounds) {
			k = "le" + strconv.FormatInt(histBounds[i], 10)
		}
		m[k] = n
	}
	return m
}

// Note counts a call's resolved identity: a hit by its source, or a miss,
// and an account mismatch. Once per call.
func (c *Cache) Note(id Identity) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if id.Source == SourceNone {
		c.stats.misses++
	} else {
		c.stats.hits[id.Source.String()]++
	}
	if id.Mismatch {
		c.stats.mismatch++
	}
}

// NoteWait counts how long a call waited for its credential's lookup, in
// mode "observe" or "enforce".
func (c *Cache) NoteWait(mode string, d time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.stats.waitMS[mode]; h != nil {
		h.add(d)
	}
}

// Stats are the cache's counters.
type Stats struct {
	Lookup          bool                         `json:"lookup"`
	Entries         int                          `json:"entries"`
	Accounts        int                          `json:"accounts"`
	InFlight        int                          `json:"in_flight"`
	Hits            map[string]uint64            `json:"hits"`
	Misses          uint64                       `json:"misses"`
	Lookups         map[string]uint64            `json:"lookups"`
	ByResolver      map[string]map[string]uint64 `json:"by_resolver"`
	RecentFailures  []Failure                    `json:"recent_failures"`
	NoResolver      []NoResolver                 `json:"no_resolver"`
	OtherKinds      map[string]map[string]uint64 `json:"other_kinds"`
	LookupMS        map[string]uint64            `json:"lookup_ms"`
	WaitMS          map[string]map[string]uint64 `json:"wait_ms"`
	AccountMismatch uint64                       `json:"account_mismatch"`
	// Override is the override partition's (Cache.BeginOverride): its
	// entries, its lookups in flight, and the lookups it couldn't start
	// (lookups' ratelimited counts them too). Entries and InFlight above are
	// transparent traffic's.
	Override OverrideStats `json:"override"`
}

// OverrideStats are the override partition's counters.
type OverrideStats struct {
	Entries     int    `json:"entries"`
	InFlight    int    `json:"in_flight"`
	RateLimited uint64 `json:"ratelimited"`
}

// Stats returns the counters.
func (c *Cache) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Stats{Lookup: c.cfg.Lookup, Entries: c.main.creds.len(), Accounts: c.accounts.len(), InFlight: len(c.main.inflight),
		Override: OverrideStats{Entries: c.over.creds.len(), InFlight: len(c.over.inflight), RateLimited: c.over.ratelimited},
		Hits:     map[string]uint64{}, Misses: c.stats.misses, Lookups: map[string]uint64{}, LookupMS: c.stats.lookupMS.out(),
		WaitMS: map[string]map[string]uint64{}, AccountMismatch: c.stats.mismatch}
	for k, v := range c.stats.hits {
		s.Hits[k] = v
	}
	for k, v := range c.stats.lookups {
		s.Lookups[k] = v
	}
	s.ByResolver = map[string]map[string]uint64{}
	for r, m := range c.stats.resolver {
		s.ByResolver[r] = maps.Clone(m)
	}
	s.RecentFailures = slices.Clone(c.stats.failures)
	s.OtherKinds = map[string]map[string]uint64{}
	for k, m := range c.stats.others {
		s.OtherKinds[k] = maps.Clone(m)
	}
	for k, n := range c.stats.noRes {
		k.Calls = n
		s.NoResolver = append(s.NoResolver, k)
	}
	slices.SortFunc(s.NoResolver, func(a, b NoResolver) int {
		if a.Calls != b.Calls {
			return cmp.Compare(b.Calls, a.Calls)
		}
		return cmp.Compare(a.Host+a.Kind+a.Client+a.Route, b.Host+b.Kind+b.Client+b.Route)
	})
	for k, h := range c.stats.waitMS {
		s.WaitMS[k] = h.out()
	}
	return s
}
