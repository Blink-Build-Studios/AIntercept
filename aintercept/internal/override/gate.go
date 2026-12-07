// Package override is override mode's organization gate (docs/OVERRIDE.md):
// a client that sets its base URL to an alias host reaches the alias's
// upstream with the same rules as transparent interception, and its calls are
// refused when the provider says its credential acts in an organization
// outside the deployment's list.
//
// The gate decides per request, at the request's headers, from what the
// provider itself said about the credential (server-verified memberships);
// a request's own headers can only narrow that, never allow:
//
//   - The org checked is the one the request names (OpenAI-Organization,
//     chatgpt-account-id), else the credential's own (an Anthropic
//     credential has exactly one; otherwise its single or default one).
//   - Refused when the checked org is outside the list.
//   - Allowed only when it's in the list and the provider confirmed it for
//     the credential: Anthropic, the identity lookup's org; OpenAI, the orgs
//     /v1/me lists (its default is the key's own); ChatGPT, the accounts its
//     resolver's response lists; Anthropic also the org its response header
//     (anthropic-organization-id) named for an earlier, successful call with
//     the credential. OpenAI's response header (openai-organization) names
//     the org, not its ID, so it teaches nothing.
//   - Unknown (allowed, and recorded) otherwise: memberships not yet known,
//     no resolver, or a provider that names no org.
//
// Scaling budget: one map read and one LRU read per override request; one
// LRU write per response that names an org. State: one small entry per live
// credential per pod (MaxEntries, TTL), like the identity cache. Nothing is
// shared between pods, so a credential's first call on each pod can pass as
// unknown.
package override

import (
	"container/list"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
)

// The org check's outcomes (calls.org_check).
const (
	CheckAllowed   = "allowed"   // the checked org is listed and confirmed for the credential
	CheckDenied    = "denied"    // the checked org is outside the list, or not the credential's: refused
	CheckUnknown   = "unknown"   // not known yet, or the provider names no org: allowed
	CheckUnchecked = "unchecked" // allowAnyOrganization: no list to check against
	CheckMismatch  = "mismatch"  // the response named another org than the one checked
	CheckSkipped   = "skipped"   // the gate didn't answer (observer slow or down): passed, fail open
)

// The providers whose organizations gate (override.organizations' keys).
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	ProviderChatGPT   = "chatgpt"
)

// Message is what a refused client is told.
const Message = "This endpoint accepts credentials of specific organizations."

// Owners are the credentials' owners as the providers confirmed them
// (*identity.Cache).
type Owners interface {
	Get(keyHash string) (identity.Known, bool)
}

// Config configures a Gate.
type Config struct {
	// Aliases maps each alias host to its upstream host.
	Aliases map[string]string
	// Organizations are the allowed orgs by provider (anthropic, openai,
	// chatgpt). AllowAny: no list; every call is unchecked. Exactly one of
	// the two.
	Organizations map[string][]string
	AllowAny      bool
	// MaxEntries bounds the orgs learned from responses (100 000); TTL keeps
	// each (24 h).
	MaxEntries int
	TTL        time.Duration
	Now        func() time.Time
}

// Gate is one pod's org gate. Safe for concurrent use.
type Gate struct {
	aliases map[string]string
	orgs    map[string][]string
	any     bool
	owners  Owners
	ttl     time.Duration
	now     func() time.Time

	mu         sync.Mutex
	learned    *lru
	checks     map[string]uint64
	mismatches uint64
}

// New builds a Gate. owners may be nil (no lookups).
func New(cfg Config, owners Owners) (*Gate, error) {
	g := &Gate{aliases: map[string]string{}, orgs: map[string][]string{}, any: cfg.AllowAny, owners: owners,
		ttl: cfg.TTL, now: cfg.Now, checks: map[string]uint64{}}
	if g.ttl <= 0 {
		g.ttl = 24 * time.Hour
	}
	if g.now == nil {
		g.now = time.Now
	}
	max := cfg.MaxEntries
	if max <= 0 {
		max = 100_000
	}
	g.learned = newLRU(max)
	for alias, up := range cfg.Aliases {
		a, u := bareHost(alias), bareHost(up)
		if providerOf(a) != "" || a == u {
			return nil, fmt.Errorf("override alias %q is a provider host", alias)
		}
		g.aliases[a] = u
	}
	n := 0
	for p, list := range cfg.Organizations {
		if p != ProviderAnthropic && p != ProviderOpenAI && p != ProviderChatGPT {
			return nil, fmt.Errorf("override organizations: unknown provider %q (anthropic, openai or chatgpt)", p)
		}
		for _, o := range list {
			if o = strings.TrimSpace(o); o != "" {
				g.orgs[p] = append(g.orgs[p], o)
				n++
			}
		}
	}
	switch {
	case n == 0 && !cfg.AllowAny:
		return nil, fmt.Errorf("override: no organizations, and allowAnyOrganization isn't set")
	case n > 0 && cfg.AllowAny:
		return nil, fmt.Errorf("override: organizations and allowAnyOrganization, not both")
	}
	return g, nil
}

// Upstream is the upstream host of an alias (its :authority, any case or
// port), or false when it isn't one.
func (g *Gate) Upstream(alias string) (string, bool) {
	if g == nil {
		return "", false
	}
	u, ok := g.aliases[bareHost(alias)]
	return u, ok
}

// AllowAny reports whether no organizations are checked.
func (g *Gate) AllowAny() bool { return g != nil && g.any }

// Verdict is the gate's decision on one request.
type Verdict struct {
	Check string
	// Org is the org checked ("": none could be).
	Org string
}

// Refuse reports whether the request is refused.
func (v Verdict) Refuse() bool { return v.Check == CheckDenied }

// memberships is what the provider confirmed about a credential's orgs.
type memberships struct {
	orgs []string
	// def is the org a request that names none acts in ("": not known).
	def string
	// complete: orgs is every org the credential has, so one outside it isn't
	// the credential's.
	complete bool
}

func (m memberships) has(org string) bool { return slices.Contains(m.orgs, org) }

// Decide decides a request to upstream host with the credential keyHash and
// the request's raw headers.
func (g *Gate) Decide(keyHash, host string, hdrs map[string]string) Verdict {
	v := g.decide(keyHash, host, hdrs)
	g.mu.Lock()
	g.checks[v.Check]++
	g.mu.Unlock()
	return v
}

func (g *Gate) decide(keyHash, host string, hdrs map[string]string) Verdict {
	if g.any {
		return Verdict{Check: CheckUnchecked}
	}
	p := providerOf(host)
	if p == "" {
		return Verdict{Check: CheckUnknown}
	}
	m := g.memberships(keyHash, p)
	checked := namedOrg(p, hdrs)
	if checked == "" {
		checked = m.def
	}
	switch {
	case checked == "":
		return Verdict{Check: CheckUnknown}
	case !slices.Contains(g.orgs[p], checked):
		return Verdict{Check: CheckDenied, Org: checked}
	case m.has(checked):
		return Verdict{Check: CheckAllowed, Org: checked}
	case m.complete:
		return Verdict{Check: CheckDenied, Org: checked} // an allowed org the credential isn't in
	}
	return Verdict{Check: CheckUnknown, Org: checked}
}

// memberships is what's known of a credential's orgs at provider p: its
// confirmed owner's, and what its responses named.
func (g *Gate) memberships(keyHash, p string) memberships {
	var m memberships
	if keyHash == "" {
		return m
	}
	if g.owners != nil {
		if k, ok := g.owners.Get(keyHash); ok {
			switch p {
			case ProviderAnthropic:
				if k.OrgID != "" {
					m = memberships{orgs: []string{k.OrgID}, def: k.OrgID, complete: true}
				}
			case ProviderOpenAI:
				if orgs := strings.Fields(k.Memberships); len(orgs) > 0 {
					m = memberships{orgs: orgs, complete: true}
					if slices.Contains(orgs, k.OrgID) {
						m.def = k.OrgID
					} else if len(orgs) == 1 {
						m.def = orgs[0]
					}
				}
			case ProviderChatGPT:
				if orgs := strings.Fields(k.Memberships); len(orgs) > 0 {
					m = memberships{orgs: orgs, complete: true}
					switch {
					case slices.Contains(orgs, k.AccountID):
						m.def = k.AccountID
					case len(orgs) == 1:
						m.def = orgs[0]
					}
				}
			}
		}
	}
	g.mu.Lock()
	l, ok := g.learned.get(learnedKey(p, keyHash), g.now())
	g.mu.Unlock()
	if !ok {
		return m
	}
	switch p {
	case ProviderAnthropic: // one org: the newest the provider named
		return memberships{orgs: []string{l.def}, def: l.def, complete: true}
	default:
		for _, o := range l.orgs {
			if !m.has(o) {
				m.orgs = append(m.orgs, o)
			}
		}
		if l.def != "" {
			m.def = l.def
		}
	}
	return m
}

// Learn learns from a response to a call with the credential: the org the
// provider's header named (respOrg), for a request with these (raw) headers,
// answered with status. Only a success (2xx) is the provider vouching for
// the credential: an error's header confirms nothing.
func (g *Gate) Learn(keyHash, host string, reqHdrs map[string]string, respOrg string, status int) {
	if g == nil || keyHash == "" || respOrg == "" || status < 200 || status > 299 {
		return
	}
	p := providerOf(host)
	if p != ProviderAnthropic { // OpenAI's header names the org, not its ID; ChatGPT's names none
		return
	}
	named := namedOrg(p, reqHdrs)
	if named != "" && named != respOrg {
		return // the response contradicts what was named: confirms neither (counted as a mismatch)
	}
	now := g.now()
	key := learnedKey(p, keyHash)
	g.mu.Lock()
	defer g.mu.Unlock()
	l, _ := g.learned.get(key, now)
	n := &learned{orgs: slices.Clone(l.orgs), def: l.def}
	if p == ProviderAnthropic || named == "" {
		n.def = respOrg
	}
	if !slices.Contains(n.orgs, respOrg) {
		n.orgs = append(n.orgs, respOrg)
		if len(n.orgs) > maxLearnedOrgs {
			n.orgs = n.orgs[len(n.orgs)-maxLearnedOrgs:]
		}
	}
	g.learned.put(key, *n, now.Add(g.ttl))
}

// maxLearnedOrgs bounds the orgs kept per credential.
const maxLearnedOrgs = 8

// Mismatch counts a response that named another org than the one checked.
func (g *Gate) Mismatch() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.mismatches++
	g.mu.Unlock()
}

// Stats are the gate's counters, for /stats.
type Stats struct {
	Aliases    int               `json:"aliases"`
	Checks     map[string]uint64 `json:"checks"`
	Mismatches uint64            `json:"mismatches"`
	Learned    int               `json:"learned"`
}

// Stats is a snapshot of the counters.
func (g *Gate) Stats() Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	return Stats{Aliases: len(g.aliases), Checks: maps.Clone(g.checks), Mismatches: g.mismatches, Learned: g.learned.len()}
}

// NamedOrg is the org a request to host names, from its (raw) headers: the
// OpenAI-Organization header to api.openai.com, chatgpt-account-id to
// chatgpt.com; "" for Anthropic, whose credentials have one org.
func NamedOrg(host string, hdrs map[string]string) string {
	return namedOrg(providerOf(host), hdrs)
}

func namedOrg(p string, hdrs map[string]string) string {
	var name string
	switch p {
	case ProviderOpenAI:
		name = "openai-organization"
	case ProviderChatGPT:
		name = "chatgpt-account-id"
	default:
		return ""
	}
	for k, v := range hdrs {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// providerOf is the provider whose orgs gate a host's calls ("": none).
func providerOf(host string) string {
	switch bareHost(host) {
	case "api.anthropic.com":
		return ProviderAnthropic
	case "api.openai.com":
		return ProviderOpenAI
	case "chatgpt.com":
		return ProviderChatGPT
	}
	return ""
}

// bareHost is a host lowercased, without a port or trailing dot.
func bareHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	return strings.TrimSuffix(h, ".")
}

func learnedKey(p, keyHash string) string { return p + "\x00" + keyHash }

// ── LRU ──────────────────────────────────────────────────────────────────────

// learned is what a credential's responses named: the orgs, and the one a
// request naming none acts in.
type learned struct {
	orgs []string
	def  string
}

type lru struct {
	max int
	ll  *list.List
	m   map[string]*list.Element
}

type lruEntry struct {
	key     string
	val     learned
	expires time.Time
}

func newLRU(max int) *lru { return &lru{max: max, ll: list.New(), m: map[string]*list.Element{}} }

func (l *lru) get(key string, now time.Time) (learned, bool) {
	el := l.m[key]
	if el == nil {
		return learned{}, false
	}
	en := el.Value.(*lruEntry)
	if !now.Before(en.expires) {
		l.ll.Remove(el)
		delete(l.m, key)
		return learned{}, false
	}
	l.ll.MoveToFront(el)
	return en.val, true
}

func (l *lru) put(key string, val learned, expires time.Time) {
	if el := l.m[key]; el != nil {
		en := el.Value.(*lruEntry)
		en.val, en.expires = val, expires
		l.ll.MoveToFront(el)
		return
	}
	l.m[key] = l.ll.PushFront(&lruEntry{key: key, val: val, expires: expires})
	for l.ll.Len() > l.max {
		old := l.ll.Back()
		l.ll.Remove(old)
		delete(l.m, old.Value.(*lruEntry).key)
	}
}

func (l *lru) len() int { return l.ll.Len() }
