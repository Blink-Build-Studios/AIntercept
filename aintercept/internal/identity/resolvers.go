package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// The providers' resolvers (docs/PROVIDERS.md, "Identity"):
//
//	credential                         lookup                                          gives
//	Anthropic OAuth (sk-ant-oat…)      GET api.anthropic.com/api/oauth/profile         person, org
//	  without the profile scope        GET api.anthropic.com/api/claude_code/policy_limits  org (its header)
//	Anthropic API key (sk-ant-api…)    GET api.anthropic.com/v1/organizations/me       org; person from the Directory
//	any other sk-ant- kind             GET api.anthropic.com/v1/organizations/me       org, when it answers
//	cloud-session worker (sk-ant-si…)  GET api.anthropic.com/v1/code/sessions/{cse_id}/worker  org (its header)
//	OpenAI API key (sk-…)              GET api.openai.com/v1/me                        person, default org
//	ChatGPT / Codex (JWT bearer)       GET chatgpt.com/backend-api/wham/accounts/check the claims' account, confirmed
//	claude.ai session (sessionKey)     GET claude.ai/api/account                       person; org when it has one
//	Gemini API key                     none (a key belongs to a project, not a person)
//
// Each URL is fixed here: a request's Host never chooses where its token goes.
// One takes a single id from the request (Scoped): the worker's session, which
// every address its token reaches names. The id is validated strictly, and is
// the only part of any lookup's URL a request supplies.

// Resolvers are the providers' resolvers, in the order they're tried. dir is
// the Anthropic admin directory (nil: off).
func Resolvers(dir *Directory) []Resolver {
	return []Resolver{anthropicOAuth{}, anthropicKey{dir: dir}, anthropicOther{}, anthropicWorker{}, openAIKey{}, chatGPT{}, claudeSession{}}
}

// Scoped is a resolver whose lookup's address names one id from the request
// (anthropicWorker's session). The cache asks it with Scope's id, never
// Lookup.
type Scoped interface {
	// Scope is the request's id, from its (raw) headers, validated; ok false
	// when there's none, or it isn't valid: then the resolver doesn't take
	// the credential, and no lookup is made.
	Scope(hdrs map[string]string) (id string, ok bool)
	// LookupScoped is Lookup at the address id names (id as Scope returned it).
	LookupScoped(ctx context.Context, c *http.Client, origin, token, id string) (*Owner, error)
}

const userAgent = "aintercept-identity"

// maxBody bounds a lookup's response.
const maxBody = 1 << 20

// getJSON GETs url and decodes a 200's JSON body into v. Its errors carry
// only the status (StatusError), a timeout, or ErrShape: never the request,
// so never the token.
func getJSON(ctx context.Context, c *http.Client, url string, hdrs map[string]string, v any) error {
	_, err := getJSONHeader(ctx, c, url, hdrs, v)
	return err
}

// getJSONHeader is getJSON that also returns a 200's response headers.
func getJSONHeader(ctx context.Context, c *http.Client, url string, hdrs map[string]string, v any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("bad lookup URL")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	for k, val := range hdrs {
		req.Header.Set(k, val)
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("lookup request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &StatusError{Code: resp.StatusCode, Challenge: resp.Header.Get("cf-mitigated") == "challenge"}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("lookup response failed")
	}
	if json.Unmarshal(b, v) != nil {
		return nil, ErrShape
	}
	return resp.Header, nil
}

// tokenKind is a token's type marker, safe to show and to record: a JWT is
// "jwt"; an sk-… token keeps "sk" and up to two marker segments after it
// ("sk-ant-oat01", "sk-ant-admin01", "sk-proj"), never the secret that
// follows; anything else is "other".
//
// It's strict, since what follows the markers is the secret: a segment is a
// marker only when it's a known one (markers) or lowercase letters and a
// two-digit version ("oat01", kindVersioned), and when a dash and at least
// minSecret more characters follow it. Any other segment ends the kind, so a
// token of an unexpected structure gives fewer markers ("sk-ant", "sk"),
// never a character of its secret.
func tokenKind(tok string) string {
	switch {
	case tok == "":
		return ""
	case isJWT(tok):
		return "jwt"
	case !strings.HasPrefix(tok, "sk-") && tok != "sk":
		return "other"
	}
	kind, rest := "sk", tok[len("sk"):]
	for range 2 {
		seg, more, ok := strings.Cut(strings.TrimPrefix(rest, "-"), "-")
		if !strings.HasPrefix(rest, "-") || !ok || len(more) < minSecret || !markers[seg] && !kindVersioned.MatchString(seg) {
			break
		}
		kind, rest = kind+"-"+seg, "-"+more
	}
	return kind
}

// minSecret is the fewest characters a token's secret has: a segment
// followed by fewer may be the secret itself, so it's never a marker.
const minSecret = 16

// markers are the marker segments without a version: Anthropic's (ant; si, a
// cloud-session worker's) and OpenAI's (proj, svcacct, admin).
var markers = map[string]bool{"ant": true, "si": true, "proj": true, "svcacct": true, "admin": true}

// kindVersioned is a versioned marker segment: "oat01", "api03", "admin01",
// "sid01".
var kindVersioned = regexp.MustCompile(`^[a-z]{2,8}[0-9]{2}$`)

func isJWT(tok string) bool {
	return strings.HasPrefix(tok, "eyJ") && strings.Count(tok, ".") == 2
}

// ── Anthropic ────────────────────────────────────────────────────────────────

const anthropicHost = "api.anthropic.com"

// anthropicOAuth: Claude Code's OAuth token. The lookup is the client's own
// call (/api/oauth/profile); Observe reads that and /api/claude_cli/bootstrap
// when the client makes them.
type anthropicOAuth struct{}

func (anthropicOAuth) Provider() string { return "anthropic" }
func (anthropicOAuth) Name() string     { return "anthropic-oauth" }
func (anthropicOAuth) Origin() string   { return "https://" + anthropicHost }

func (anthropicOAuth) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == anthropicHost && strings.HasPrefix(tok, "sk-ant-oat")
}

func (anthropicOAuth) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	hdrs := map[string]string{"Authorization": "Bearer " + token, "anthropic-beta": "oauth-2025-04-20"}
	var body json.RawMessage
	if err := getJSON(ctx, c, origin+"/api/oauth/profile", hdrs, &body); err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusForbidden && !se.Challenge {
			if o := oauthOrg(ctx, c, origin, hdrs); o != nil {
				return o, nil
			}
		}
		return nil, err
	}
	a := events.AccountFromResponse("/api/oauth/profile", body, "")
	if a == nil {
		return nil, ErrShape
	}
	return &Owner{AccountID: a.AccountID, Email: a.Email, Name: a.Name, OrgID: a.OrgID, Org: a.Org}, nil
}

// oauthOrg is the organization of an OAuth token the profile refused for
// lack of scope (claude setup-token's, the Agent SDK's, the desktop app's
// environment runner's): /api/claude_code/policy_limits, which those tokens
// reach, names it in its anthropic-organization-id header. Nil when it
// doesn't.
func oauthOrg(ctx context.Context, c *http.Client, origin string, hdrs map[string]string) *Owner {
	var body json.RawMessage
	h, err := getJSONHeader(ctx, c, origin+"/api/claude_code/policy_limits", hdrs, &body)
	if err != nil || h.Get("anthropic-organization-id") == "" {
		return nil
	}
	return &Owner{OrgID: h.Get("anthropic-organization-id")}
}

// Type names an OAuth token without the profile scope (claude setup-token's,
// the Agent SDK's): its lookup names only the organization (oauthOrg).
func (anthropicOAuth) Type(o *Owner) string {
	if o.Person() {
		return "anthropic-oauth"
	}
	return "anthropic-oauth-inference"
}

func (anthropicOAuth) Observe(e *events.Event) *Owner {
	a := e.Auth
	if a == nil || a.AccountID == "" || e.Status != http.StatusOK || hostOf(e.Host) != anthropicHost || !events.IsAccountPath(e.Path) {
		return nil
	}
	return &Owner{AccountID: a.AccountID, Email: a.Email, Name: a.Name, OrgID: a.OrgID, Org: a.Org}
}

// anthropicKey: an Anthropic API key. Its lookup names only the organization
// (the key belongs to it); the person who created the key comes from the
// admin directory, when the operator supplies an admin key.
type anthropicKey struct{ dir *Directory }

func (anthropicKey) Provider() string { return "anthropic" }
func (anthropicKey) Name() string     { return "anthropic-key" }
func (anthropicKey) Origin() string   { return "https://" + anthropicHost }

func (anthropicKey) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == anthropicHost && strings.HasPrefix(tok, "sk-ant-api")
}

func (k anthropicKey) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	o, err := orgOfKey(ctx, c, origin, token)
	if err != nil {
		return nil, err
	}
	if k.dir != nil {
		p, ok, ready := k.dir.Match(token)
		switch {
		case ok:
			o.AccountID, o.Email, o.Name = p.AccountID, p.Email, p.Name
		case !ready:
			o.Incomplete = true
		}
	}
	return o, nil
}

// orgOfKey is the organization /v1/organizations/me names for token, sent
// as x-api-key: it answers for any API-key kind.
func orgOfKey(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	var org struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := getJSON(ctx, c, origin+"/v1/organizations/me", map[string]string{
		"x-api-key": token, "anthropic-version": "2023-06-01",
	}, &org); err != nil {
		return nil, err
	}
	if org.ID == "" || org.Type != "" && org.Type != "organization" {
		return nil, ErrShape
	}
	return &Owner{OrgID: org.ID, Org: org.Name}, nil
}

// anthropicOther: an sk-ant- credential of a kind no resolver of its own
// takes (issue #159; an Admin API key, a kind that's new), sent to the API as
// a key (x-api-key or a bearer token, never a cookie). It's asked
// /v1/organizations/me like an API key, and names the organization when the
// provider answers. A cloud-session worker's token (sk-ant-si) is left out:
// anthropicWorker's (issue #135). Its type stays other, its token kind says which kind it is;
// one whose lookup fails is recorded exactly as before it was looked up
// (Cache.lookup: no_lookup, other).
type anthropicOther struct{}

func (anthropicOther) Provider() string { return "anthropic" }
func (anthropicOther) Name() string     { return "anthropic-other" }
func (anthropicOther) Origin() string   { return "https://" + anthropicHost }

func (anthropicOther) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == anthropicHost && strings.HasPrefix(tok, "sk-ant-") && tokenKind(tok) != "sk-ant-si" &&
		sentAsKey(hdrs, tok)
}

func (anthropicOther) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	return orgOfKey(ctx, c, origin, token)
}

// Type: the credential's type is other, whatever its lookup said.
func (anthropicOther) Type(*Owner) string { return "other" }

// sentAsKey reports whether tok is the request's x-api-key or bearer token,
// not a cookie's.
func sentAsKey(hdrs map[string]string, tok string) bool {
	for k, v := range hdrs {
		switch strings.ToLower(k) {
		case "x-api-key":
			if strings.TrimSpace(v) == tok {
				return true
			}
		case "authorization":
			if _, t, ok := strings.Cut(v, " "); ok && strings.TrimSpace(t) == tok || strings.TrimSpace(v) == tok {
				return true
			}
		}
	}
	return false
}

// anthropicWorker: a Claude Code cloud session's worker token (sk-ant-si…,
// issue #135). No fixed endpoint answers it: every address it reaches names
// its session (/v1/code/sessions/{cse_id}/worker…). The lookup is the
// worker's own GET of its session's worker, with the id from the request's
// own path (Scope), and names the organization in its
// anthropic-organization-id header; nothing names a person. Only a bearer
// token sent to api.anthropic.com on a worker path is taken.
type anthropicWorker struct{}

func (anthropicWorker) Provider() string { return "anthropic" }
func (anthropicWorker) Name() string     { return "anthropic-worker" }
func (anthropicWorker) Origin() string   { return "https://" + anthropicHost }

func (w anthropicWorker) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	_, scoped := w.Scope(hdrs)
	return tok, hostOf(host) == anthropicHost && tokenKind(tok) == "sk-ant-si" && scoped && sentAsBearer(hdrs, tok)
}

// sessionID is a cloud session's id, as the worker's paths carry it: cse_
// and 24 letters and digits (every one seen; a longer or shorter one isn't
// looked up).
var sessionID = regexp.MustCompile(`^cse_[A-Za-z0-9]{24}$`)

// workerPath is the prefix of every path a worker's token reaches.
const workerPath = "/v1/code/sessions/"

// Scope is the session id in the request's path, /v1/code/sessions/{id}/worker
// or a path under it, when it's a valid one (sessionID).
func (anthropicWorker) Scope(hdrs map[string]string) (string, bool) {
	var path string
	for k, v := range hdrs {
		if strings.EqualFold(k, ":path") {
			path = v
		}
	}
	path, _, _ = strings.Cut(path, "?")
	rest, ok := strings.CutPrefix(path, workerPath)
	if !ok {
		return "", false
	}
	id, tail, _ := strings.Cut(rest, "/")
	if !sessionID.MatchString(id) || tail != "worker" && !strings.HasPrefix(tail, "worker/") {
		return "", false
	}
	return id, true
}

// Lookup: a worker's token is looked up only at its session (LookupScoped).
func (anthropicWorker) Lookup(context.Context, *http.Client, string, string) (*Owner, error) {
	return nil, errors.New("a worker's lookup needs its session")
}

func (anthropicWorker) LookupScoped(ctx context.Context, c *http.Client, origin, token, id string) (*Owner, error) {
	if !sessionID.MatchString(id) {
		return nil, errors.New("not a session id")
	}
	var body json.RawMessage
	h, err := getJSONHeader(ctx, c, origin+workerPath+id+"/worker", map[string]string{
		"Authorization": "Bearer " + token, "anthropic-version": "2023-06-01",
	}, &body)
	if err != nil {
		return nil, err
	}
	org := strings.TrimSpace(h.Get("anthropic-organization-id"))
	if org == "" {
		return nil, nil
	}
	return &Owner{OrgID: org}, nil
}

// sentAsBearer reports whether tok is the request's bearer token.
func sentAsBearer(hdrs map[string]string, tok string) bool {
	for k, v := range hdrs {
		if strings.EqualFold(k, "authorization") {
			if _, t, ok := strings.Cut(v, " "); ok && strings.TrimSpace(t) == tok {
				return true
			}
		}
	}
	return false
}

// ── OpenAI ───────────────────────────────────────────────────────────────────

// openAIKey: an OpenAI API key. /v1/me names the key's user and their
// organizations (parsed tolerantly: an undocumented shape).
type openAIKey struct{}

func (openAIKey) Provider() string { return "openai" }
func (openAIKey) Name() string     { return "openai-key" }
func (openAIKey) Origin() string   { return "https://api.openai.com" }

func (openAIKey) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == "api.openai.com" && strings.HasPrefix(tok, "sk-") && !isJWT(tok)
}

func (openAIKey) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	var me struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
		Orgs  struct {
			Data []struct {
				ID        string `json:"id"`
				Title     string `json:"title"`
				Name      string `json:"name"`
				IsDefault bool   `json:"is_default"`
			} `json:"data"`
		} `json:"orgs"`
	}
	if err := getJSON(ctx, c, origin+"/v1/me", map[string]string{"Authorization": "Bearer " + token}, &me); err != nil {
		return nil, err
	}
	if me.ID == "" && me.Email == "" {
		return nil, nil
	}
	o := &Owner{AccountID: me.ID, Email: me.Email, Name: me.Name}
	var member []string
	for _, org := range me.Orgs.Data {
		if org.ID != "" {
			member = append(member, org.ID)
		}
	}
	slices.Sort(member)
	o.Memberships = strings.Join(member, " ") // the orgs the key's user is in: the org gate's memberships
	for i, org := range me.Orgs.Data {
		if org.IsDefault || i == 0 {
			o.OrgID, o.Org = org.ID, org.Title
			if o.Org == "" {
				o.Org = org.Name
			}
		}
		if org.IsDefault {
			break
		}
	}
	return o, nil
}

// chatGPT: a ChatGPT sign-in's JWT (Codex). Its claims name the person; the
// lookup is Codex's own accounts/check, which answers only a token ChatGPT
// accepts. When it lists the account the claims name, the claims are
// confirmed: the identity is the claims', now CREDENTIAL.
type chatGPT struct{}

func (chatGPT) Provider() string { return "chatgpt" }
func (chatGPT) Name() string     { return "chatgpt" }
func (chatGPT) Origin() string   { return "https://chatgpt.com" }

func (chatGPT) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == "chatgpt.com" && isJWT(tok)
}

func (chatGPT) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	claims := events.AuthIdentityFromHeaders(map[string]string{"authorization": "Bearer " + token})
	if claims == nil || claims.AccountID == "" || claims.Email == "" && claims.Name == "" {
		return nil, nil
	}
	var check struct {
		Accounts json.RawMessage `json:"accounts"`
	}
	if err := getJSON(ctx, c, origin+"/backend-api/wham/accounts/check", map[string]string{
		"Authorization": "Bearer " + token, "chatgpt-account-id": claims.AccountID,
	}, &check); err != nil {
		return nil, err
	}
	// A workspace is named by its id: the id the request's
	// chatgpt-account-id header and the token's chatgpt_account_id claim
	// carry (confirmed on real captures, issue #150; the corpus's
	// openai/codex/accounts-check*). An account's other ids (its user's,
	// account_user_id) never name the workspace.
	type account struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		IsDeactivated bool   `json:"is_deactivated"`
	}
	var list []account
	if json.Unmarshal(check.Accounts, &list) != nil {
		// The other shape: a map of workspace id to {account: {...}}.
		var m map[string]struct {
			Account account `json:"account"`
		}
		if json.Unmarshal(check.Accounts, &m) != nil {
			return nil, ErrShape
		}
		for id, e := range m {
			a := e.Account
			a.ID = id
			list = append(list, a)
		}
	}
	var owner *Owner
	var member []string
	for _, a := range list {
		if a.IsDeactivated || a.ID == "" {
			continue
		}
		if !slices.Contains(member, a.ID) {
			member = append(member, a.ID)
		}
		if owner == nil && a.ID == claims.AccountID {
			owner = &Owner{AccountID: claims.AccountID, Email: claims.Email, Name: claims.Name, Org: a.Name}
		}
	}
	if owner == nil {
		return nil, nil // the token doesn't reach the account its claims name
	}
	slices.Sort(member)
	owner.Memberships = strings.Join(member, " ") // the workspaces the token reaches: the org gate's memberships
	return owner, nil
}

// ── claude.ai ────────────────────────────────────────────────────────────────

const claudeAIHost = "claude.ai"

// claudeSession: a claude.ai session (the web app, the Claude desktop app),
// whose credential is the sessionKey cookie. /api/account names the signed-in
// person, and their organizations: one is named only when there's exactly
// one, since which one the session works in isn't part of the account. The
// lookup sends the headers the app sends with it, never the request's other
// cookies.
type claudeSession struct{}

func (claudeSession) Provider() string { return "claude.ai" }
func (claudeSession) Name() string     { return "claude-ai-session" }
func (claudeSession) Origin() string   { return "https://" + claudeAIHost }

func (claudeSession) Credential(host string, hdrs map[string]string) (string, bool) {
	tok := events.APIKeyAt(host, hdrs)
	return tok, hostOf(host) == claudeAIHost && strings.HasPrefix(tok, "sk-ant-")
}

func (claudeSession) Lookup(ctx context.Context, c *http.Client, origin, token string) (*Owner, error) {
	var a struct {
		UUID        string `json:"uuid"`
		Email       string `json:"email_address"`
		FullName    string `json:"full_name"`
		DisplayName string `json:"display_name"`
		Memberships []struct {
			Organization struct {
				UUID string `json:"uuid"`
				Name string `json:"name"`
			} `json:"organization"`
		} `json:"memberships"`
	}
	if err := getJSON(ctx, c, origin+"/api/account", map[string]string{
		"Cookie": "sessionKey=" + token, "anthropic-client-platform": "web_claude_ai",
	}, &a); err != nil {
		return nil, err
	}
	if a.UUID == "" || a.Email == "" && a.FullName == "" && a.DisplayName == "" {
		return nil, ErrShape
	}
	o := &Owner{AccountID: a.UUID, Email: a.Email, Name: a.FullName}
	if o.Name == "" {
		o.Name = a.DisplayName
	}
	if len(a.Memberships) == 1 {
		o.OrgID, o.Org = a.Memberships[0].Organization.UUID, a.Memberships[0].Organization.Name
	}
	return o, nil
}
