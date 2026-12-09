package identity

import (
	"container/list"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// Config configures a Cache. Zero values take the defaults.
type Config struct {
	// Lookup asks the provider about each new credential. Off: the cache
	// still learns from observed account responses.
	Lookup bool
	// Providers limits lookups to these resolvers' providers (empty: all).
	Providers []string
	// Timeout bounds one lookup (2 s).
	Timeout time.Duration
	// MaxInFlight bounds concurrent lookups (8); RatePerSecond and Burst
	// bound how fast they start (5/s, burst 20). A credential whose lookup
	// can't start is a miss; its next call tries again.
	MaxInFlight   int
	RatePerSecond float64
	Burst         int
	// MaxEntries bounds each of the two maps (by credential, by account),
	// least recently used out first (100 000).
	MaxEntries int
	// TTL keeps an answer (24 h); NegativeTTL a refusal (401, 403), an
	// answer that names no one, or a response of the wrong shape (1 h);
	// ErrorTTL a failure (timeout, 5xx) or an incomplete answer (60 s).
	TTL, NegativeTTL, ErrorTTL time.Duration
	// Origin, for tests only, sends every lookup to this origin instead of
	// the provider's.
	Origin string
	// Client makes the lookups, straight to the provider (default: a client
	// with the system roots and no proxy through Envoy).
	Client *http.Client
	// Resolvers are the providers' (default: Resolvers(nil)).
	Resolvers []Resolver
	// Learned receives each lookup's outcome (and each owner observed), to
	// record. It must not block.
	Learned func(Learned)
	Now     func() time.Time
}

// Learned is what a pod just learned about a credential (handoff §11U): a
// lookup's outcome, an owner observed, or that no lookup is made for it. The
// owner is set only for a person or org_only outcome; never the token.
type Learned struct {
	KeyHash, KeyHint string
	Owner
	// How: "lookup" (asked the provider), "observed" (its account response
	// to a call with the credential), or "" (no lookup).
	How string
	NS  int64
	// Outcome is one of the Outcome constants; HTTPStatus the lookup's
	// status when the provider answered with an error (0: none).
	Outcome    string
	HTTPStatus int
	// Attempts is the credential's failed lookups in a row, this one
	// included (0 for a success or no lookup); NextNS when it's looked up
	// again on its next call (its cache entry's expiry).
	Attempts int
	NextNS   int64
	// Type is the credential's type: the resolver's Name (with
	// anthropic-oauth-inference for an OAuth token without the profile
	// scope); for one no resolver of its own takes, anthropic-worker (a
	// cloud-session worker's sk-ant-si token) or other. TokenKind is the
	// token's type marker (tokenKind: "sk-ant-admin01", never its secret),
	// which says what an other is; "" in an observed owner's. Provider is the company that
	// serves the host (events.ProviderOf), Host the host without its port,
	// Client the User-Agent's first token (its product and version).
	Type, TokenKind, Provider, Host, Client string
	// ServiceAccount marks a key that belongs to a service, not a person
	// (an OpenAI service-account key): no lookup is made for it (handoff §11V).
	ServiceAccount bool
}

// A lookup's outcome (Learned.Outcome), as the credentials table keeps it.
const (
	OutcomePerson      = "person"      // the provider named the account
	OutcomeOrgOnly     = "org_only"    // it named only the organization
	OutcomeRefused     = "refused"     // 401 or 403
	OutcomeChallenged  = "challenged"  // a bot challenge in front of the provider
	OutcomeInvalid     = "invalid"     // an answer of a shape it doesn't know, or one naming no one
	OutcomeUnreachable = "unreachable" // a timeout, a transport failure or another status
	OutcomeNoLookup    = "no_lookup"   // no lookup: no resolver takes it, lookups are off, or its provider isn't looked up
)

// outcomeOf is a lookup result's (result) outcome.
func outcomeOf(res string, o *Owner) string {
	switch res {
	case "ok":
		if o.Person() {
			return OutcomePerson
		}
		return OutcomeOrgOnly
	case "unauthorized", "forbidden":
		return OutcomeRefused
	case "challenged":
		return OutcomeChallenged
	case "parse", "unknown":
		return OutcomeInvalid
	}
	return OutcomeUnreachable
}

// noLookup is the cache's entry for a credential no lookup is made for: like
// a refusal's (nil), it's kept NegativeTTL, so it's recorded once per pod per
// NegativeTTL; unlike one, the credential's calls still count in /stats'
// no_resolver.
var noLookup = &Known{How: OutcomeNoLookup}

// Known is what the cache holds for a credential.
type Known struct {
	Owner
	How string
	NS  int64 // when it was learned
}

// Pending is a credential's lookup in flight.
type Pending struct{ done chan struct{} }

// Done is closed when the lookup has ended.
func (p *Pending) Done() <-chan struct{} { return p.done }

// Wait waits up to d for the lookup to end, and reports whether it has. A nil
// Pending has nothing to wait for.
func (p *Pending) Wait(d time.Duration) bool {
	if p == nil {
		return true
	}
	select {
	case <-p.done:
		return true
	default:
	}
	if d <= 0 {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.done:
		return true
	case <-t.C:
		return false
	}
}

// Cache is one pod's credential owners (see the package comment). Safe for
// concurrent use; a nil Cache knows nothing and looks nothing up.
type Cache struct {
	cfg    Config
	client *http.Client

	mu       sync.Mutex
	creds    *lru // key hash → *Known (nil: refused or failed; noLookup)
	accounts *lru // account id → *Known
	inflight map[string]*Pending
	fails    map[string]int // key hash → failed lookups in a row, for those failing now
	closed   bool
	lookups  sync.WaitGroup
	tokens   float64
	refilled time.Time
	stats    counters
}

// New builds a Cache.
func New(cfg Config) *Cache {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 2 * time.Second
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = 8
	}
	if cfg.RatePerSecond <= 0 {
		cfg.RatePerSecond = 5
	}
	if cfg.Burst <= 0 {
		cfg.Burst = 20
	}
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = 100_000
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 24 * time.Hour
	}
	if cfg.NegativeTTL <= 0 {
		cfg.NegativeTTL = time.Hour
	}
	if cfg.ErrorTTL <= 0 {
		cfg.ErrorTTL = time.Minute
	}
	if cfg.Resolvers == nil {
		cfg.Resolvers = Resolvers(nil)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Learned == nil {
		cfg.Learned = func(Learned) {}
	}
	c := &Cache{cfg: cfg, client: cfg.Client, creds: newLRU(cfg.MaxEntries), accounts: newLRU(cfg.MaxEntries),
		inflight: map[string]*Pending{}, fails: map[string]int{}, tokens: float64(cfg.Burst), refilled: cfg.Now()}
	if c.client == nil {
		// Straight to the provider: never back through Envoy (no proxy).
		c.client = &http.Client{Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true,
			MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 5 * time.Second}}
	}
	c.stats.init()
	return c
}

// Get is the credential's confirmed owner, when known.
func (c *Cache) Get(keyHash string) (Known, bool) {
	if c == nil || keyHash == "" {
		return Known{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.creds.get(keyHash, c.cfg.Now()); ok && k != nil && k != noLookup {
		return *k, true
	}
	return Known{}, false
}

// ByAccount is the owner last confirmed for an account, when known.
func (c *Cache) ByAccount(accountID string) (Known, bool) {
	if c == nil || accountID == "" {
		return Known{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.accounts.get(accountID, c.cfg.Now()); ok && k != nil {
		return *k, true
	}
	return Known{}, false
}

// Begin is called at a request's headers (raw, before redaction): it starts
// a lookup for a credential the cache has no answer for, when a resolver can
// look it up. It returns the credential's lookup in flight (started now or
// by an earlier call: one per credential), or nil when there is none. A
// credential on a provider's host that no lookup is made for (no resolver
// takes it, lookups are off, or its provider isn't looked up) is recorded as
// no_lookup, once per NegativeTTL.
func (c *Cache) Begin(keyHash, keyHint, host string, hdrs map[string]string) *Pending {
	if c == nil || keyHash == "" {
		return nil
	}
	now := c.cfg.Now()
	c.mu.Lock()
	if k, ok := c.creds.get(keyHash, now); ok {
		if k == noLookup && c.cfg.Lookup {
			c.noResolver(host, hdrs)
		}
		c.mu.Unlock()
		return nil
	}
	if p := c.inflight[keyHash]; p != nil {
		c.mu.Unlock()
		return p
	}
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	var r Resolver
	var token string
	service := serviceAccount(host, hdrs)
	if c.cfg.Lookup && !service {
		if r, token = c.resolver(host, hdrs); r == nil {
			c.noResolver(host, hdrs)
		}
	}
	if r == nil {
		var l *Learned
		if provider := events.ProviderOf(host); provider != "" {
			c.creds.put(keyHash, noLookup, now.Add(c.cfg.NegativeTTL))
			l = &Learned{KeyHash: keyHash, KeyHint: keyHint, NS: now.UnixNano(), Outcome: OutcomeNoLookup,
				NextNS: now.Add(c.cfg.NegativeTTL).UnixNano(), Type: c.typeOf(host, hdrs), TokenKind: tokenKind(events.APIKey(hdrs)),
				Provider: provider, Host: hostOf(host), Client: requestOf(hdrs).Client, ServiceAccount: service}
			c.stats.other(l.Type, l.TokenKind, l.Outcome)
		}
		c.mu.Unlock()
		if l != nil {
			c.cfg.Learned(*l)
		}
		return nil
	}
	if len(c.inflight) >= c.cfg.MaxInFlight || !c.take(now) {
		c.stats.lookups["ratelimited"]++
		c.mu.Unlock()
		return nil
	}
	p := &Pending{done: make(chan struct{})}
	c.inflight[keyHash] = p
	c.lookups.Add(1)
	c.mu.Unlock()
	go c.lookup(r, token, keyHash, keyHint, host, requestOf(hdrs), p)
	return p
}

// noResolver counts a call whose credential no allowed resolver takes, in
// /stats. Called with mu held.
func (c *Cache) noResolver(host string, hdrs map[string]string) {
	if tok := events.APIKey(hdrs); tok != "" {
		req := requestOf(hdrs)
		c.stats.noResolver(NoResolver{Host: hostOf(host), Kind: tokenKind(tok), Client: req.Client, Route: req.Route})
	}
}

// serviceAccount is whether the request's credential is a key that belongs to
// a service, not a person, by its provider and the key itself (never its
// hint): an OpenAI service-account key (`sk-svcacct-…`). No account endpoint
// names a person for one, so it isn't looked up.
func serviceAccount(host string, hdrs map[string]string) bool {
	return events.ProviderOf(host) == events.ProviderOpenAI && strings.HasPrefix(events.APIKey(hdrs), "sk-svcacct-")
}

// typeOf is the type of a credential no lookup is made for: the name of a
// resolver of its own that would take it (lookups off, or its provider not
// looked up), else anthropic-worker for a cloud-session worker's token, else
// other (the kinds anthropicOther takes too).
func (c *Cache) typeOf(host string, hdrs map[string]string) string {
	for _, r := range c.cfg.Resolvers {
		if _, catchAll := r.(anthropicOther); catchAll {
			continue
		}
		if tok, ok := r.Credential(host, hdrs); ok && tok != "" {
			return r.Name()
		}
	}
	if tokenKind(events.APIKey(hdrs)) == "sk-ant-si" {
		return "anthropic-worker"
	}
	return "other"
}

// requestOf is what a failed lookup's /stats entry says about the request
// that started it: the client (the User-Agent's first token) and the path's
// first two segments.
func requestOf(hdrs map[string]string) Failure {
	var f Failure
	for k, v := range hdrs {
		switch strings.ToLower(k) {
		case "user-agent":
			f.Client, _, _ = strings.Cut(v, " ")
		case ":path":
			p, _, _ := strings.Cut(v, "?")
			if parts := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 3); len(parts) >= 2 {
				f.Route = "/" + parts[0] + "/" + parts[1]
			} else if p != "" {
				f.Route = "/" + parts[0]
			}
		}
	}
	return f
}

// Close starts no more lookups and waits for those in flight (each bounded
// by Timeout), so what they learn is passed to Learned before Close returns.
func (c *Cache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.lookups.Wait()
}

// resolver is the first allowed resolver that takes the request's
// credential, and the token.
func (c *Cache) resolver(host string, hdrs map[string]string) (Resolver, string) {
	for _, r := range c.cfg.Resolvers {
		if len(c.cfg.Providers) > 0 && !slices.Contains(c.cfg.Providers, r.Provider()) {
			continue
		}
		if tok, ok := r.Credential(host, hdrs); ok && tok != "" {
			return r, tok
		}
	}
	return nil, ""
}

// take takes a token from the rate limit's bucket. Called with mu held.
func (c *Cache) take(now time.Time) bool {
	c.tokens = min(float64(c.cfg.Burst), c.tokens+now.Sub(c.refilled).Seconds()*c.cfg.RatePerSecond)
	c.refilled = now
	if c.tokens < 1 {
		return false
	}
	c.tokens--
	return true
}

// maxFailing bounds the credentials whose failed lookups in a row are counted.
const maxFailing = 10_000

// lookup asks the provider, keeps the answer and records the outcome. The
// token lives only here: it's never logged, kept or put in an error.
func (c *Cache) lookup(r Resolver, token, keyHash, keyHint, host string, req Failure, p *Pending) {
	defer c.lookups.Done()
	origin := r.Origin()
	if c.cfg.Origin != "" {
		origin = c.cfg.Origin
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	t := time.Now()
	o, err := r.Lookup(ctx, c.client, origin, token)
	took := time.Since(t)
	cancel()
	res := result(o, err)
	now := c.cfg.Now()
	if _, catchAll := r.(anthropicOther); catchAll && res != "ok" {
		c.notLookedUp(r, token, keyHash, keyHint, host, req, res, err, took, now)
		close(p.done)
		return
	}
	learned := Learned{KeyHash: keyHash, KeyHint: keyHint, How: "lookup", NS: now.UnixNano(), Outcome: outcomeOf(res, o),
		Type: r.Name(), TokenKind: tokenKind(token), Provider: events.ProviderOf(host), Host: hostOf(host), Client: req.Client}
	c.mu.Lock()
	c.stats.lookups[res]++
	req.Resolver, req.Result, req.KeyHint, req.At = r.Name(), res, keyHint, now.UTC().Format(time.RFC3339)
	var se *StatusError
	if errors.As(err, &se) {
		req.Status = se.Code
	}
	learned.HTTPStatus = req.Status
	c.stats.note(r.Name(), res, res == "ok" && !o.Person(), req)
	c.stats.lookupMS.add(took)
	var expires time.Time
	switch {
	case res == "ok":
		expires = now.Add(c.cfg.TTL)
		if o.Incomplete {
			expires = now.Add(c.cfg.ErrorTTL)
		}
		k := &Known{Owner: *o, How: "lookup", NS: now.UnixNano()}
		k.Incomplete = false
		c.store(keyHash, k, expires)
		delete(c.fails, keyHash)
		learned.Owner = k.Owner
		if t, ok := r.(typer); ok {
			learned.Type = t.Type(o)
		}
	case res == "timeout" || res == "error":
		expires = now.Add(c.cfg.ErrorTTL)
		c.creds.put(keyHash, nil, expires)
		learned.Attempts = c.failed(keyHash)
	default:
		expires = now.Add(c.cfg.NegativeTTL)
		c.creds.put(keyHash, nil, expires)
		learned.Attempts = c.failed(keyHash)
	}
	learned.NextNS = expires.UnixNano()
	c.stats.other(learned.Type, learned.TokenKind, learned.Outcome)
	delete(c.inflight, keyHash)
	c.mu.Unlock()
	if res != "ok" {
		slog.Info("identity lookup", "provider", r.Provider(), "resolver", r.Name(), "key_hint", keyHint, "result", res,
			"status", req.Status, "client", req.Client, "route", req.Route, "ms", took.Milliseconds())
	}
	c.cfg.Learned(learned)
	close(p.done)
}

// notLookedUp ends a catch-all lookup (anthropicOther) that failed, however
// it failed: the credential is what it was before such lookups were made (a
// kind no resolver takes), so it's kept and recorded as no lookup made, type
// other, until NegativeTTL; this call counts under no_resolver, as its next
// ones will. The lookup itself counts in lookups and by_resolver, never as a
// failure: an unknown kind's refusal is expected.
func (c *Cache) notLookedUp(r Resolver, token, keyHash, keyHint, host string, req Failure, res string, err error, took time.Duration, now time.Time) {
	expires := now.Add(c.cfg.NegativeTTL)
	l := Learned{KeyHash: keyHash, KeyHint: keyHint, NS: now.UnixNano(), Outcome: OutcomeNoLookup, NextNS: expires.UnixNano(),
		Type: "other", TokenKind: tokenKind(token), Provider: events.ProviderOf(host), Host: hostOf(host), Client: req.Client}
	status := 0
	var se *StatusError
	if errors.As(err, &se) {
		status = se.Code
	}
	c.mu.Lock()
	c.stats.lookups[res]++
	c.stats.count(r.Name(), res, false)
	c.stats.lookupMS.add(took)
	c.creds.put(keyHash, noLookup, expires)
	c.stats.noResolver(NoResolver{Host: hostOf(host), Kind: l.TokenKind, Client: req.Client, Route: req.Route})
	c.stats.other(l.Type, l.TokenKind, l.Outcome)
	delete(c.inflight, keyHash)
	c.mu.Unlock()
	slog.Debug("identity lookup: a kind no resolver of its own takes isn't answered", "resolver", r.Name(), "key_hint", keyHint,
		"kind", l.TokenKind, "result", res, "status", status, "client", req.Client, "route", req.Route)
	c.cfg.Learned(l)
}

// failed counts a credential's failed lookup and returns its failures in a
// row. Called with mu held; bounded by maxFailing (one past it drops another's
// count, which starts again from 1).
func (c *Cache) failed(keyHash string) int {
	if _, ok := c.fails[keyHash]; !ok && len(c.fails) >= maxFailing {
		for k := range c.fails {
			delete(c.fails, k)
			break
		}
	}
	c.fails[keyHash]++
	return c.fails[keyHash]
}

// typer is a resolver whose lookup can name a narrower type than its Name.
type typer interface {
	// Type is the credential's type given the lookup's owner.
	Type(o *Owner) string
}

// store keeps a credential's owner, and its account's. Called with mu held.
func (c *Cache) store(keyHash string, k *Known, expires time.Time) {
	c.creds.put(keyHash, k, expires)
	if k.AccountID != "" && k.Person() {
		c.accounts.put(k.AccountID, k, expires)
	}
}

// Observe learns from a call's complete row (after extraction): a provider's
// account response to a call with the credential names its owner. A
// credential newly linked to an account is recorded; one already known with
// the same account is only refreshed.
func (c *Cache) Observe(e *events.Event) {
	if c == nil || e.KeyHash == "" || e.Synthetic {
		return
	}
	for _, r := range c.cfg.Resolvers {
		ob, ok := r.(Observer)
		if !ok {
			continue
		}
		o := ob.Observe(e)
		if o == nil || o.AccountID == "" {
			continue
		}
		now := c.cfg.Now()
		k := &Known{Owner: *o, How: "observed", NS: now.UnixNano()}
		c.mu.Lock()
		old, had := c.creds.get(e.KeyHash, now)
		c.store(e.KeyHash, k, now.Add(c.cfg.TTL))
		delete(c.fails, e.KeyHash)
		c.mu.Unlock()
		if !had || old == nil || old.AccountID != o.AccountID {
			client, _, _ := strings.Cut(e.Client["user-agent"], " ")
			c.cfg.Learned(Learned{KeyHash: e.KeyHash, KeyHint: e.KeyHint, Owner: k.Owner, How: "observed", NS: k.NS,
				Outcome: OutcomePerson, NextNS: now.Add(c.cfg.TTL).UnixNano(), Type: r.Name(),
				Provider: events.ProviderOf(e.Host), Host: hostOf(e.Host), Client: client})
		}
		return
	}
}

// ── LRU ──────────────────────────────────────────────────────────────────────

type lru struct {
	max int
	ll  *list.List
	m   map[string]*list.Element
}

type lruEntry struct {
	key     string
	val     *Known
	expires time.Time
}

func newLRU(max int) *lru { return &lru{max: max, ll: list.New(), m: map[string]*list.Element{}} }

// get is a live entry's value (nil for a negative one), touching it; an
// expired one is removed.
func (l *lru) get(key string, now time.Time) (*Known, bool) {
	el := l.m[key]
	if el == nil {
		return nil, false
	}
	en := el.Value.(*lruEntry)
	if !now.Before(en.expires) {
		l.ll.Remove(el)
		delete(l.m, key)
		return nil, false
	}
	l.ll.MoveToFront(el)
	return en.val, true
}

func (l *lru) put(key string, val *Known, expires time.Time) {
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
