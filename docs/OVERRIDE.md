# Override mode: opt in by base URL

Transparent interception needs each device to trust the interception CA and
to have its DNS steered to the proxy (WARP, a hosts file, PAC). Override mode
needs neither: a client sets its **base URL** to an alias host the deployment
publishes, and AIntercept forwards to the provider with exactly the same
rules as transparent mode:

- capture, in the deployment's interception mode;
- the identity lookup;
- the endpoint catalog and sampling;
- Interceptor callbacks, and enforcement (`interceptor.enforce`).

It works for anything that can set a base URL: CI, containers, servers, and
laptops off the managed fleet. Clients need nothing installed: the alias's
certificate is publicly trusted (the ingress's).

Issue #140 is the design; this page is how it works and how to turn it on.
It ships **off** (`override.enabled: false`).

## How a call flows

```
client ──https──▶ ingress (TLS: Cloudflare's edge, a load balancer, ACME)
        ──http──▶ Envoy's override listener (Service envoy-override, :8080)
                    virtual host = the alias (exact match; any other Host: 404)
                    1. the ingress's headers removed
                    2. the org gate (observer, request headers only)
                    3. the observing filter (and the enforcing one, in scope)
                    4. :authority rewritten to the upstream
        ──https──▶ the upstream's own cluster (verified TLS, SNI, SAN)
```

- **A separate listener.** The transparent listener and its SNI filter chains
  are unchanged.
- **One virtual host per alias,** matching the alias exactly (any port). Any
  other `Host` gets Envoy's own 404, never forwarded and never recorded.
- **The upstream's existing cluster:** a dedicated route's, or for a host only
  the catch-all serves, the dynamic forward proxy's (docs/PROVIDERS.md,
  "Adding a domain without code"). `host_rewrite_literal` sets `:authority` to
  the upstream, so upstream TLS, SNI and the SAN check are transparent mode's.
- **Streaming and protocols as on the transparent routes:** SSE, HTTP/2
  including gRPC (cleartext HTTP/2 to the listener works too), WebSocket
  upgrades (Codex's `responses` socket), `timeout: 0s`, `idle_timeout: 300s`.
- **Recorded as the upstream's call.** `calls.host` is the upstream, so the
  catalog, `kind`, the resolvers, the Interceptor's formats, attribution and
  the UI treat it exactly as transparent traffic. Two columns say it came
  through an alias: `calls.alias` and `calls.org_check` (below).

## Configuration

```yaml
override:
  enabled: true
  aliases:                        # alias host -> upstream host
    - { host: claude.example.com, upstream: api.anthropic.com }
    - { host: openai.example.com, upstream: api.openai.com }
    - { host: codex.example.com,  upstream: chatgpt.com }
  organizations:                  # whose credentials may use the aliases
    anthropic: []                 # anthropic-organization-id values
    openai: []                    # OpenAI organization IDs (org-…)
    chatgpt: []                   # ChatGPT workspace (account) IDs (chatgpt-account-id)
  allowAnyOrganization: false     # required to be true when every list is empty
  listener:
    port: 8080                    # plain HTTP behind a TLS-terminating ingress…
    tls: { secretName: "" }       # …or TLS here, from a kubernetes.io/tls Secret
  trustedProxies: []              # CIDRs that may name the client's IP
  clientIPHeader: cf-connecting-ip
```

The chart refuses, with the reason:

- an alias whose upstream isn't an `interception.allowlist` host (a host, not
  a wildcard entry);
- an alias that isn't a hostname, is listed twice, or is itself an
  intercepted host;
- `enabled` with no organizations and `allowAnyOrganization: false`: a public
  alias with no org gate is an open relay that records anyone's traffic (this
  mirrors `api.auth.allowUnauthenticated`). Organizations and
  `allowAnyOrganization` together are refused too;
- an alias to `api.anthropic.com`, `api.openai.com` or `chatgpt.com` whose
  provider's list is empty (every credential would be refused once known);
- a trusted proxy that isn't a CIDR (IPv4 up to /32, IPv6 up to /128,
  IPv4-mapped IPv6 included);
- a listener port outside 1-65535, or one the Envoy pod already uses (443,
  9901, 9000, 9001). Without a `listener` or `tls` block the listener is plain
  HTTP on 8080.

The observer gets the same settings as `OBSERVER_OVERRIDE_ALIASES`,
`OBSERVER_OVERRIDE_ORGANIZATIONS_{ANTHROPIC,OPENAI,CHATGPT}` and
`OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION`. Its `/stats` has an `override`
block: decisions by outcome, mismatches, and the orgs learned; and
`identity.override`, the alias's own lookups (below, "Its own lookup budget").

## The org gate

An alias forwards whatever it receives with the caller's own credential. The
org gate is what makes it yours: **a call is refused when the provider says
its credential acts in an organization outside your lists.**

It runs in the observer as an ext_proc filter that sees only the request
headers and blocks on them, ahead of the observing filter, so the decision is
made before the request goes upstream. It buffers nothing.

It decides **per request**, from what the provider itself said about the
credential (its server-verified memberships). Request headers only narrow the
decision, never widen it:

1. **The org checked** is the one the request names (`OpenAI-Organization` to
   `api.openai.com`, `chatgpt-account-id` to `chatgpt.com`), else the
   credential's own: an Anthropic credential has exactly one; otherwise its
   single or default one.
2. **Refused** when the checked org is outside the list. A client that names
   an outside org is refused before the call.
3. **Allowed** only when the checked org is in the list **and** the provider
   confirmed it for the credential:
   - Anthropic: the identity lookup's organization (the OAuth profile, the
     policy-limits fallback, `/v1/organizations/me` for an API key or any other
     `sk-ant-` kind it answers for), or the
     `anthropic-organization-id` an earlier response named;
   - OpenAI: the organizations the identity lookup's `/v1/me` lists for the
     key's user (`orgs.data[].id`); a call that names no org acts in its
     default (`is_default`). Confirmed against a real lookup: a project key's
     `/v1/me` lists its user's orgs by ID. The response's `openai-organization`
     header names the org (a slug such as `example-co`), **not** its ID, so it
     never confirms or refuses anything;
   - ChatGPT: the workspaces the identity lookup's
     `/backend-api/wham/accounts/check` lists, each by its entry's `id`: the
     id a request's `chatgpt-account-id` header names (confirmed on real
     captures). A credential naming an allowed workspace it isn't in is
     refused.
4. **Unknown** otherwise: allowed, and recorded `org_check: unknown`.

| `org_check` | Means | The call |
|---|---|---|
| `allowed` | The checked org is listed and the provider confirmed it for the credential | Forwarded |
| `denied` | The checked org is outside the list, or isn't the credential's | Refused: 403 in the provider's own error shape (`extproc/deny.go`), "This endpoint accepts credentials of specific organizations." |
| `unknown` | Not known yet (no lookup yet, the lookup failed or is still running, no resolver), or the upstream names no org | Forwarded |
| `mismatch` | Forwarded, but the response named another org than the one checked | Forwarded; counted on `/stats` |
| `unchecked` | `allowAnyOrganization`: there's no list | Forwarded; no gate filter at all |
| `skipped` | The gate didn't answer in time (observer slow or down): Envoy failed open | Forwarded |

**Never a client header to allow.** Naming an allowed org, sending
`anthropic-organization-id`, or forging the gate's own verdict headers
(`x-aintercept-org-check`, stripped by Envoy before the gate) can't turn an
unknown or foreign credential into `allowed`. A request that names its org twice, with
different values, is refused: the provider might act in either.

**One credential per request.** A request carrying more than one credential
(two or more of `Authorization`, `x-api-key`, `api-key`, `x-goog-api-key`, a
`?key=` query and a session cookie), or one repeated with different values,
is refused before anything else (`org_check: denied`, reason
`multiple_credentials`). The provider might authenticate with a different
one than the gate checked: Anthropic prefers `x-api-key` to a bearer. The
check reads every header Envoy passed, repeats included, and so does the key
hash the gate checks: a blank value (white space, a no-break space) is no
credential, so a blank `Authorization`, or a blank repeat of `x-api-key`,
beside another org's key is that key's, and refused when its org is.

**The response's org header is server data.** `anthropic-organization-id` is
learned from **every** successful (2xx) response, override or transparent, and
cached per credential; an error response's header confirms nothing (the
identity cache's size and TTL). So an inference-only OAuth token, or an API key
whose account endpoint refuses it, becomes known after its first call, and its
later calls are allowed or refused. OpenAI's `openai-organization` names the
org rather than its ID, and ChatGPT names no org, so for those two the lookup
is the only source.

**The wait.** A credential new to the pod waits up to
`observer.identityLookup.enforceMaxWaitMs` (300 ms) for its lookup, as an
enforced call does. Envoy gives the gate that plus 500 ms (at least the
observing filter's 1 s); past it, or on any error, Envoy lets the call
through, as observe mode does.

**Per pod.** The caches are per pod, as the identity cache is. A credential's
first call on each pod can pass while its org is still unknown.

**Its own lookup budget.** Anyone who reaches an alias can send it
credentials. The lookups the gate and an override call start have a budget
and cache entries of their own (`observer.identityLookup.override`: 2 in
flight, 1 a second, a burst of 5, 10 000 entries), so a flood of made-up
credentials through an alias can't use up the lookups transparent traffic
needs or evict the owners it relies on. A credential transparent traffic
already knows isn't looked up again, and an owner either learns is known to
both. `/stats` counts the alias's lookups that couldn't start
(`identity.override.ratelimited`), so a flood shows. While its budget is used
up, a new credential through the alias is `unknown` (allowed) until its first
successful response names its org: the same as any unknown credential.

**Gemini** keys name no organization: an alias to
`generativelanguage.googleapis.com` is always `unknown`, and allowed. Don't
publish a Gemini alias where that matters. The same holds for any catch-all
upstream, and claude.ai.

## Fail open, and what it means

The override listener fails open, exactly as transparent observe mode does:
while the observer is down or slow, an alias **passes calls unchecked** (and
unrecorded, if the observer is down). There's no 503 guard. Keep
network-level controls on the aliases for that window: the ingress's rate
limiting and WAF, or source restrictions where your clients allow it.

Enforced paths (`interceptor.enforce`) still fail closed, as on the
transparent listener: the enforcing filter refuses calls while no observer is
up.

## The client's IP: trusted proxies

`override.trustedProxies` lists the CIDRs allowed to say who the client is,
e.g. the cloudflared pods' range. Envoy decides, with its own original-IP
detection:

- **From a trusted peer,** the client is the one `clientIPHeader` names
  (`cf-connecting-ip`, or `x-forwarded-for`'s last entry).
- **From any other peer,** that header is stripped before anything reads it,
  and the client is the connection's own address. A forged
  `cf-connecting-ip` changes nothing.

The observer records the address Envoy determined; `observer.clientIPHeaders`
doesn't apply to override calls. The ingress's own headers
(`override.ingressHeaders`, and every `cf-*` by `ingressHeaderPrefixes`) are
removed before the observer and the upstream, so the provider sees the
request as the client sent it.

## Clients

Each client's base URL setting. **None is verified against a capture yet**:
the owner verifies each when override is turned on ("Verifying a client",
below), and this table is updated then.

| Client | Setting | Status |
|---|---|---|
| Claude Code | `ANTHROPIC_BASE_URL=https://<alias of api.anthropic.com>` (API-key and OAuth-token calls; `claude login` stays direct) | Not yet verified against a capture |
| Anthropic SDKs | `ANTHROPIC_BASE_URL`, or `base_url` (Python) / `baseURL` (TypeScript): `https://<alias>`, no `/v1` | Not yet verified against a capture |
| OpenAI SDKs | `OPENAI_BASE_URL`, or `base_url` / `baseURL`: `https://<alias of api.openai.com>/v1` | Not yet verified against a capture |
| Codex | With an API key: `OPENAI_BASE_URL=https://<alias of api.openai.com>/v1`. Signed in with ChatGPT: `chatgpt_base_url = "https://<alias of chatgpt.com>/backend-api/"` in `~/.codex/config.toml`. Which calls honour each, and that its `responses` WebSocket works through the alias, is what the capture checks | Not yet verified against a capture |
| Cursor and OpenAI-compatible tools | Their custom OpenAI base URL: `https://<alias of api.openai.com>/v1`. Only their OpenAI-compatible model calls use it: a tool's own backend traffic (Cursor's) doesn't | Not yet verified against a capture |

**Logins are unaffected:** a client's login flow (`claude.ai`, the console,
`auth.openai.com`) still goes straight to the provider. Only API traffic uses
the alias.

### Verifying a client

1. Turn override on in a deployment in `interceptionMode: full`.
2. Point the client at the alias and make one model call (Codex: one
   WebSocket turn).
3. Find the call in the raw files and write it as a case with
   `capture-fixture` (docs/PROVIDERS.md, "Adding a case") into
   `<provider>/<client>/<shape>-override`, next to its transparent twin. The
   case's alias is replaced with `override.example.com`;
   `TestCorpusOverrideTwins` checks it reads the same fields as the twin.
4. Remove its lines from the corpus's `KNOWN_GAPS`, and mark the client
   verified in the table above.

Until then, `TestCorpusThroughAnAlias` replays every transparent case through
the override path and checks every field reads the same.

## A deployment behind a Cloudflare tunnel (an example)

- Run `cloudflared` in the cluster, and set `override.trustedProxies` to its
  pods' CIDR (and `clientIPHeader: cf-connecting-ip`, the default).
- A public hostname per alias on the tunnel: `<alias>` →
  `http://envoy-override.<namespace>.svc.cluster.local:8080`. The certificate
  is Cloudflare's edge's: nothing to install on clients.
- No Access application on the aliases: the org gate is the gate (clients
  only set a base URL).
- Optional Cloudflare rate limiting or WAF rules on the aliases; they're also
  the control for the fail-open window above.

Any ingress works that terminates TLS and hands Envoy the request with its
`Host`. To terminate TLS in Envoy instead, set
`override.listener.tls.secretName` to a `kubernetes.io/tls` Secret (e.g.
cert-manager's) covering every alias, and `override.service.type:
LoadBalancer`. Envoy watches the mounted files, so a renewal is picked up
without a restart.

## What's recorded

Exactly what transparent mode records, including bodies where the deployment
records them. That now covers anyone who sends traffic to an alias: publish
aliases accordingly.

- `calls.host`: the upstream. `calls.alias`: the alias it came through.
  `calls.org_check`: the gate's verdict. Both empty for transparent calls.
- The coverage review should report `org_check: unknown` daily: its volume,
  and its credentials by type (`docs/MCP.md`). Unknown is how a deployment
  notices a foreign credential whose org is never learned.

## Limits

- **Per pod:** a credential's first call on each pod can pass as unknown.
- **No ChatGPT response header** names a workspace; ChatGPT memberships come
  from the lookup only.
- **OpenAI** memberships come from `/v1/me` only: a key whose lookup fails
  stays unknown, and is allowed.
- **Autoscaling** (KEDA) counts the transparent listener's connections only.
- **Per-alias rate limits** belong to the ingress, not AIntercept.
