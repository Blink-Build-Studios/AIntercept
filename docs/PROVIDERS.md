# Onboarding an inference provider

Support for a provider is spread over Envoy configs, Go packages, SQL in two
languages and several docs. This is the list of every place a new provider (or
a new client of an existing one) has to be added, with the file, what to add
and how to test it. Work down it in order; the last section says when the
provider is done.

The examples are the providers supported today: Anthropic (`api.anthropic.com`,
Claude Code), OpenAI (`api.openai.com`), the ChatGPT backend (`chatgpt.com`,
Codex), Gemini (`generativelanguage.googleapis.com`) and claude.ai.

A new client starts with no code at all: route its traffic to the proxy and
let it be observed (next section). What arrives says what to build.

## Adding a domain without code

A domain in the allowlist is intercepted, observed and forwarded with no
change to the Envoy config. Nothing is parsed yet: that's what the rest of
this document adds, and the traffic shows what it needs.

1. **Allowlist.** Add the hosts to `interception.allowlist` and `helm
   upgrade`. An entry is a hostname, or `*.<domain>` for every host one label
   under it (`*.example.com` covers `a.example.com`, not `a.b.example.com`,
   as certsvc's leaf does). The chart generates Envoy's filter chain from the
   list (a server name and a certificate from certsvc for each entry), and
   sends each host without a dedicated route (§1) through the catch-all
   virtual host, which lists those hosts (never `*`), to the dynamic forward
   proxy:
   - it connects to the host the request names, resolved through
     `envoy.upstreamDnsResolvers` (never the clients' DNS, which points at
     the proxy);
   - it verifies the upstream's certificate against that name and the system
     trust store (`auto_sni`, `auto_san_validation`): one that doesn't verify
     fails the call with a 503, and nothing is forwarded unverified;
   - HTTP/1.1, HTTP/2 (gRPC included), SSE and WebSocket go through, with the
     dedicated routes' timeouts (none; 300 s idle);
   - a request whose `:authority` isn't its connection's server name (SNI),
     or is two labels under a wildcard entry, gets `421 Misdirected Request`
     (a client that shared a connection between hosts retries on a new one),
     so the proxy only ever goes where the list says.

   The observer's path probe checks each new host with the TLS handshake
   only: certsvc's leaf, through Envoy, verified against the interception
   root and with `minLeafValidity` left. It sends no request, so an unknown
   host never gets a cookieless `GET /` from every pod. To have a host's
   upstream checked too, name it in `observer.pathProbe.targets`
   (`entry=host/path`): it then gets the request, as the dedicated hosts do.
   A wildcard entry is probed only with a target naming a concrete host.
   `/healthz/path` says which mode (`tls` or `http`) each host had.
2. **Name constraints.** If the intermediate CA is name-constrained
   (`docs/PRODUCTION.md` §1), the domain must be inside the constraints:
   certsvc's startup check refuses to start otherwise, naming the host, and
   the rollout stalls with the old pods serving. A domain outside them means
   re-signing the intermediate with it added. Devices trust the root, so they
   need no change.
3. **Steering.** Send the client's traffic for those hosts to the proxy, the
   way the deployment steers the others: a DNS override, a hosts file, a PAC
   file. That's outside AIntercept: a host that's allowlisted but not steered
   stays silent.
4. **What to expect.** The calls show up with `kind = unknown` (the endpoint
   catalog doesn't name them), and their bodies' shapes in the schema samples
   as unrecognized (`docs/SCHEMA_REPORT.md`: structure only, never values).
   After a day of traffic, run the coverage-review skill (`docs/MCP.md`): it
   turns the new host's endpoints into issues, one per endpoint worth
   parsing, which is where the sections below begin.

The catch-all is observe only. `interceptor.enforce` needs a dedicated route,
and the chart refuses an enforce host without one. A dedicated route also
takes precedence over the catch-all for its host.

## Removing a provider

Removing a provider, built-in or not, is configuration too: drop its hosts
from `interception.allowlist` and `helm upgrade`. Everything that lists
hosts follows the allowlist:
- Envoy: its filter chain entries and certificates go, and, for a host with
  a dedicated route, its virtual host, clusters and enforce routes. Nothing
  else in the config changes (`TestRemovedProvider`).
- certsvc stops minting for it (`CERT_ALLOWLIST`).
- The path probe stops probing it; a `observer.pathProbe.targets` entry for
  it is ignored, so the defaults can stay.

An `interceptor.enforce` scope on a removed host is refused: remove the scope
too. Stop steering the host to the proxy as well, or its clients get a TLS
failure: Envoy no longer serves it. Its parsing (the endpoint catalog,
identity, the Interceptor's formats) stays in the code and is simply unused.

## The test rule

**Every transformation, extraction and callback for a provider has a unit test
on an anonymized real capture: one test per extracted field per traffic
shape.** A traffic shape is one way the provider's traffic arrives: a JSON
body, an event stream, a compressed body, a WebSocket turn, an error. A field
is anything AIntercept reads out of it: the model, each token count, the stop
reason, a tool call, the account, an identity. So a provider with three
shapes that yields eight fields has up to 24 cases.

The cases are the **capture corpus**,
`aintercept/internal/events/testdata/captures/<provider>/<client>/<shape>/`:
one real call per directory, anonymized, replayed through the observer's own
code by `TestCorpus` (`aintercept/internal/extproc/corpus_test.go`): the
ext_proc server in observe mode, the processor's extraction, the records the
raw files hold, the Interceptor's callbacks (contract v2) and the identity
lookup. Each field the code reads is its own test, named by the case and the
field, so a failure says which shape broke and where. `make check` runs it.

ChatGPT in a browser is left out of the corpus for now: that work is
deferred. claude.ai's cases are under `anthropic/claude-desktop/`: its account
endpoint (the claude.ai session's identity lookup), and its Connect-RPC chat
(`rpc-*`, `error-*-connect`: the Interceptor's claude.ai support). Its REST
completion has no case yet: no capture holds its body.

### Adding a case

When a capture shows something new (a client version, a parser miss, an
`unparsed` counter rising, a field the code doesn't read), **the fix's PR adds
the anonymized case first, as a failing test, then the fix.** Onboarding a
provider starts the same way: a case for each of its traffic shapes.

1. Find the call in the raw files (`<prefix>/raw/…`, from the object store, in
   full interception mode; copy what you need into the gitignored `data/`).
   From `aintercept/`:

        go run ./cmd/aintercept capture-fixture -raw ../data/raw -list

   lists each call: its id, host, path, status, user agent, body sizes, and a
   WebSocket's turns. Take the smallest call that shows the shape.
2. Write the case:

        go run ./cmd/aintercept capture-fixture -raw ../data/raw -call <id> \
          -out internal/events/testdata/captures/<provider>/<client>/<shape> \
          -denylist ../scripts/real-data-denylist.sha256

   It writes `meta.json` (provider, client and version, API, shape, the day
   it was captured), `request.json` and `response.json` (method, host, path, headers,
   status), the bodies decoded (`request-body.*`, `response-body.*`; the replay
   encodes them again as they came) or a WebSocket's messages
   (`websocket.jsonl`). It replaces:
   - credentials: raw rows have them redacted already, and the tool refuses a
     row that doesn't. The replay builds a stand-in of the same kind (the case
     says which, and for a ChatGPT token its claims, anonymized);
   - identifiers (accounts, orgs, devices, sessions, requests, tool calls,
     emails, IPs) with fakes of the same shape, the same fake everywhere in
     the case;
   - text (prompts, replies, tool inputs and results, system prompts, names,
     paths, hosts) with placeholder text of the same length and structure:
     letters `x`, digits `0`, punctuation and line breaks kept, the harness's
     markers kept (`convo.HarnessNotes`, patch headers, exit codes), tool input
     JSON still valid JSON;
   - base64 (images, encrypted reasoning) with the same length of valid base64;
   - protobuf (claude.ai's Connect-RPC, which has no published schema):
     walked field by field without one (`capture.Proto`, `capture.Connect`).
     Printable text is a string, anything else that parses whole is a
     message, the rest bytes (zeros of its length); strings are replaced as
     any value, except at the paths `protoPaths` lists (a model, a kind, a
     built-in tool's name); every length is re-encoded, and a Connect
     stream's compressed envelopes compressed again;
   - what the provider says about the account: every response header's value
     but the exchange's own (`content-type`, `content-encoding`, `:status`,
     …), even the rate-limit state the code reads (the test needs its header,
     not the account's numbers); plan and tier fields; in-band rate-limit
     events; moderation verdicts and the safety classifier's context;
     early-access programs; and any model name the corpus's own model calls
     don't use (a fake of the same vendor, `claude-model-3`). An MCP tool's
     parameter names are fakes, as its name is;
   - a body the code doesn't read whole (a control-plane call's: flags,
     usage, catalogs, the account's profile) is reduced to its structure:
     generic field names kept, feature flags `flag_1`, other field names
     `key_1`, strings placeholders, numbers 0, booleans false. Only the fields
     an extractor reads stay as they are (anonymized like any value). Those
     are listed in `readsOf` (`internal/capture/account.go`): a new extractor
     of a control-plane body adds its fields there, then re-extracts the case.

   Structure, field names, enum values, the corpus's model names, versions
   and token counts are kept. `-turns` keeps some of a WebSocket's turns; `-trim N` cuts long
   JSON arrays (a catalog, a long conversation) to their first and last N, for
   a shape that doesn't depend on length (it says so in `meta.json`).
   `-denylist` adds the hashes of the real identifiers it replaced, so
   `scripts/check-real-data.py` (`make check-repo`) fails if one ever reaches
   the repo: the random ones (UUIDs, long device and session ids) to the
   committed `scripts/real-data-denylist.sha256`, the guessable ones (emails,
   IPs, names, hosts, short ids) to the gitignored
   `data/real-data-denylist.local.sha256`, since their hash would give them
   away to anyone trying the likely values.
3. Read every file it wrote. When unsure whether something identifies a
   person or a company, replace it.
4. Write `expect.json`: the fields the case asserts, from what the shape
   means. `go test ./internal/extproc -run TestCorpus -update` writes every
   case's from what the code reads now; review each value against the case's
   files, and where they disagree find out which is wrong (the code: fix it
   in the same PR; the expectation: correct it). Its `shape.*` fields are the
   schema sampler's structure of the call (`docs/SCHEMA_REPORT.md`, "Body
   kinds"): its shape hash and each half's kind (and a JSON body's top-level
   keys), or the whole structure for the cases that test the sampler
   (`shapeCases` in `internal/extproc/corpus_test.go`). For every case, the
   test checks the sample carries no value of the case's bodies.
5. Run `go test ./internal/extproc -run TestCorpus`. `TestCorpusCoverage`
   checks that every shape in its list (`corpusShapes`, from the taxonomies)
   has a case, that every field the code can produce (read from the types it
   fills, so a new field needs a case) is asserted with a value by some case,
   and that each API (`meta.json`'s `api`, from the host and path) asserts the
   field families in `corpusRequire`: the common fields, the effort and tier,
   an error in the API's own shape. A new family (a setting × every API that
   carries it) is a row in that table. A gap with no real capture goes in
   `captures/KNOWN_GAPS` with the reason; never fake a capture.

## 1. Routing and TLS

| Where | What to add | Test |
|---|---|---|
| `deploy/helm/aintercept/values.yaml` `interception.allowlist`; `CERT_ALLOWLIST` in `docker-compose*.yml` and `deploy/kubernetes/certsvc.yaml` | The provider's hosts. certsvc mints a leaf for each, and the chart's Envoy serves each: a host without a dedicated route goes through the catch-all ("Adding a domain without code"). | `make up`, then a request through the proxy (`make verify`). |
| `aintercept.dedicatedRoutes` in `deploy/helm/aintercept/templates/_helpers.tpl` (the chart's); `envoy/envoy*.yaml` (local, and the source `deploy/kubernetes/envoy.yaml`'s ConfigMap is made from) | A dedicated route, for a host the Interceptor enforces on or one that needs upstream settings of its own: a row naming its virtual host, host and clusters. The chart renders the virtual host, the verified upstream cluster and its `_ws` sibling (`aintercept.upstreamCluster`) when the host is allowlisted, and generates the filter chain from the allowlist; the local configs list each host's filter chain entry, SDS secret, virtual host and clusters by hand. | `internal/chart` tests render the chart; `TestDedicatedRoutesUnchanged` pins the dedicated routes (`-update` for a deliberate change). |
| The operator's intermediate CA | The hosts in its name constraints (`docs/PRODUCTION.md` §1). certsvc refuses to start when a host can't get a leaf clients accept. | certsvc's startup check. |
| `observer.pathProbe.targets` | A gentle path for a bot-protected web host (`host=host/cdn-cgi/trace`), and a concrete host for a wildcard entry. A host the catch-all serves is probed with the TLS handshake only unless it's named here. | `/healthz/path` on a running observer (each host's `mode`). |

## 2. Credentials and redaction (`aintercept/internal/events/events.go`)

| Where | What to add | Test |
|---|---|---|
| `readCredentials` and `credentialOrder` (behind `HashAPIKey`, `KeyHint`, `APIKey` and `CredentialConflict`) | The header, query parameter or cookie that carries the credential, and the order the provider authenticates with them when a request carries more than one (Anthropic: `x-api-key`, then a bearer; OpenAI and ChatGPT: the bearer; Gemini: `x-goog-api-key`, then `?key=`). `key_hash` is the salted hash of the one its provider takes; nothing else of it is kept. A blank value (white space, a no-break space) is never taken, and a request with more than one credential is recorded as such (`credential_conflict` on its rows, `credential_conflicts` on `/stats`). | `events/gemini_key_test.go` is the pattern; `events/credprecedence_test.go`, a table of header combinations per provider. |
| `sensitiveHeaders`, `RedactHeaders`, `RedactPath` | Every credential-bearing header, cookie and query parameter, so none reaches a row. | `extproc/gemini_redaction_test.go`. |
| `scripts/real-data-denylist.sha256`, `data/real-data-denylist.local.sha256` | The hashes of the real identifiers in the captures you worked from, so none can be committed (`capture-fixture -denylist` adds a case's): the committed list only the random ones (UUIDs, long device and session ids), the gitignored local one the guessable ones (emails, IPs, names, hosts, short ids). Credential shapes are gitleaks' job (`make check-repo`). | `make check-repo`. |

## 3. Identity (`aintercept/internal/identity`)

Who each credential belongs to: what the Interceptor's `Identity` carries
(`docs/INTERCEPTOR.md`, Identity) and what the `credentials` table holds. One
`Resolver` per credential type, registered in `Resolvers` (`resolvers.go`).
The cache, the callbacks and the pipeline never mention a provider.

A resolver has:
- **`Credential(host, headers)`**: the token it can look up, by host and the
  credential's shape (`sk-ant-oat…` is an Anthropic OAuth token). Match the
  host exactly: another provider's keys can share a prefix.
- **`Origin()` and `Lookup(ctx, client, origin, token)`**: one GET to the
  provider's own account endpoint, at a path fixed in the resolver. Never take
  any part of the URL from the request. Parse tolerantly (unknown fields
  ignored); a 200 that doesn't name the owner is `ErrShape`. Errors carry only
  a status, a timeout or `ErrShape`: never the token or the body. The one
  exception is the cloud-session worker's (`Scoped`): no fixed address answers
  its token, so its lookup takes one id from the request's own path, validated
  strictly (`cse_` and 24 letters and digits), into one fixed template on the
  fixed host (`TestWorkerLookupTargetIsFixed`); an invalid id makes no
  request.
- optionally **`Observe(event)`** (the `Observer` interface): the owner named
  by the provider's own account response that passed through the proxy.

What each credential resolves to today:

| Credential | Claims | Observe | Lookup | Resolves to |
|---|---|---|---|---|
| Anthropic OAuth (`sk-ant-oat…`, Claude Code) | — (opaque) | `/api/oauth/profile`, `/api/claude_cli/bootstrap` | `GET https://api.anthropic.com/api/oauth/profile`, `Authorization: Bearer` (the client's own call) | person (account, email, name) and org: `CREDENTIAL` |
| Anthropic OAuth without the profile scope (`claude setup-token`, the Agent SDK's token, the Claude desktop app's environment runner): the profile answers 403 `oauth_scope_insufficient` | — | — | then `GET https://api.anthropic.com/api/claude_code/policy_limits` (the client's own call, which these tokens reach), reading its `anthropic-organization-id` header | the org only: no endpoint these tokens reach names the person |
| Anthropic API key (`sk-ant-api…`) | — | — | `GET https://api.anthropic.com/v1/organizations/me`, `x-api-key`, `anthropic-version: 2023-06-01` | the org; the person who created the key when the Anthropic admin directory is on (`observer.identityDirectory.anthropic.adminKeySecret`: the org's keys are listed with the Admin API, and a key whose `partial_key_hint` matches exactly one is attributed to its creator): `CREDENTIAL` |
| Claude Code cloud-session worker (`sk-ant-si…`, a bearer token on its session's worker paths, `/v1/code/sessions/{cse_id}/worker…`) | — | — | `GET https://api.anthropic.com/v1/code/sessions/{cse_id}/worker`, `Authorization: Bearer`, `anthropic-version: 2023-06-01` (the worker's own call), `cse_id` from the request's own path, reading the response's `anthropic-organization-id` header (resolver `anthropic-worker`) | the org only (`org_only`, type `anthropic-worker`): nothing a worker reaches names the person. It answers only while the session is alive; a worker token on any other path, or with an id of another shape, is `no_lookup` |
| Any other Anthropic credential (`sk-ant-…` sent to `api.anthropic.com` as `x-api-key` or a bearer token, of a kind without a row above: an Admin API key, a kind that's new; never a cloud-session worker's `sk-ant-si…` or a cookie) | — | — | `GET https://api.anthropic.com/v1/organizations/me`, `x-api-key`, `anthropic-version: 2023-06-01` (resolver `anthropic-other`) | the org when the provider answers (`org_only`, type still `other`); one it doesn't answer is recorded exactly as before it was looked up (`no_lookup`, type `other`, not a failure in `/stats`) |
| OpenAI API key (`sk-…` on `api.openai.com`) | — | — | `GET https://api.openai.com/v1/me`, `Authorization: Bearer` | person and default org: `CREDENTIAL` |
| ChatGPT / Codex (JWT bearer on `chatgpt.com`) | email, name, account (`events.AuthIdentityFromHeaders`) | — | `GET https://chatgpt.com/backend-api/wham/accounts/check` (Codex's own call), which lists the accounts a token ChatGPT accepts can reach, each workspace named by its entry's `id` (the id `chatgpt-account-id` and the claim carry; confirmed on real captures, `openai/codex/accounts-check-workspace`) | the claims, confirmed when the claims' account is listed: `CREDENTIAL`; else `CLAIMS` |
| Gemini API key | — | — | none: a key belongs to a GCP project, not a person | key hash and hint only |
| claude.ai session (`sessionKey` cookie on `claude.ai`; the web app and the Claude desktop app) | — | — | `GET https://claude.ai/api/account`, `Cookie: sessionKey=…` and `anthropic-client-platform: web_claude_ai` (never the request's other cookies) | person (account, email, name), and the org when the account belongs to exactly one: `CREDENTIAL` |

Each lookup's outcome is counted per resolver in the observer's `/stats`
(`identity.by_resolver`: `ok`, and `org_only` for an answer that names only
an organization; `unauthorized`, `forbidden`, `challenged` for a bot
challenge in front of the provider, `parse`, `timeout`, `error`), and the
latest failures are listed (`identity.recent_failures`: resolver, result,
status, key hint, client, the request's first two path segments). Calls whose
credential no resolver takes are counted by host, the token's type marker
(`sk-ant-oat01`, `jwt`: never more of the token), client and route
(`identity.no_resolver`). Credentials of type `other` are also counted by
their type marker, then outcome (`identity.other_kinds`: `org_only` when the
catch-all lookup named the org, `no_lookup` otherwise), once per record, so a
new kind shows up whether or not its lookup answers. That is how to see which
kind of credential a provider refuses, and which kinds have no lookup yet.

**The type marker** (`tokenKind`, `resolvers.go`) is strict, since what
follows it is the secret: `sk` and at most two segments after it, each a
known marker (`ant`, `si`, `proj`, `svcacct`, `admin`) or lowercase letters
and a two-digit version (`oat01`, `admin01`), and only when a dash and at
least 16 more characters follow. Any other segment ends it, so a token of an
unexpected structure gives fewer segments (`sk-ant`, `sk`), never a character
of its secret; a JWT is `jwt`, anything else `other`
(`TestTokenKindIsSafe`, `FuzzTokenKind`).

**Every outcome is also recorded** (handoff §11U, the Attribution page): each
lookup's, each owner observed, and once per pod per negative TTL each
credential on a provider's host that no lookup is made for (no resolver takes
it, lookups are off, or `OBSERVER_IDENTITY_LOOKUP_PROVIDERS` leaves its
provider out). Each is a credential row in the raw files, which the workers
load into `credentials` (docs/PIPELINE.md §3.3). A row carries the key hash and
hint (never the token), the outcome (`person`, `org_only`, `refused` for a 401
or 403, `challenged`, `invalid` for a shape it doesn't know or an answer naming
no one, `unreachable` for a timeout, a transport failure or another status,
`no_lookup`), the status, the failed lookups in a row (reset by a success), when
it's looked up again, its type (the resolver's `Name`; `anthropic-oauth-inference`
when the profile's refusal fell back to the org; `anthropic-worker` for a
cloud-session worker's `sk-ant-si…`, looked up or not; for a credential no
resolver takes, `other`),
its token kind (the type marker above, `credentials.token_kind`: what an `other`
is), its provider, host and client, and on success its owner. An OpenAI service-account key (`sk-svcacct-…`) belongs to a service, not a
person: it isn't looked up, and its `no_lookup` record says it's a service
account (from the provider and the key, never the hint; handoff §11V). Every
record is also a row in the credential's lookup log (`credential_lookups`).
A lookup the rate limit skips records nothing. A new resolver needs no more than its `Name`; one
whose lookup can name a narrower type implements `Type(owner)`.

Tests (`identity/resolvers_test.go`, `identity/outcome_test.go`): for each lookup, success, 401, 403, an
unexpected shape and a timeout against a fake server; the resolver's
eligibility (host and shape); `Observe` from a complete row; a record for each
outcome, with its type and status, and never the token. The lookup
endpoint's own call is a corpus case (`anthropic/claude-code/account-profile`,
`openai/codex/accounts-check`, `anthropic/claude-desktop/account`,
`anthropic/claude-code/policy-limits`, `anthropic/claude-code/worker`): the
replay answers the lookup with its response.

**Override mode's lookups have a budget of their own** (issue #150): anyone
who reaches an alias can send it credentials, so the lookups the org gate and
an override call start (`Cache.BeginOverride`) use a smaller budget and cache
partition (`observer.identityLookup.override`: 2 in flight, 1 a second, a
burst of 5, 10 000 entries). A flood there can't use up transparent traffic's
lookups or evict its owners; an owner either partition learns is known to
both. `/stats` counts the override lookups that couldn't start
(`identity.override.ratelimited`). Add the provider's row to the table above and to
`docs/harness-parity.md`.

**Override mode's org gate** (`aintercept/internal/override`,
docs/OVERRIDE.md): when the provider's credentials belong to organizations,
add its host to `providerOf` and `namedOrg` (the header a request names its
org in), its confirmed memberships to `Gate.memberships` (from its resolver's
`Owner`, or a response header in `events.ProviderOrgID`), and its list to the
chart (`override.organizations`, the `$providers` map in
`aintercept.overrideAliases`). Tests: `override/gate_test.go`, a case per
decision; a provider with no organizations needs nothing (its alias's calls
are `unknown`).

## 4. Parsing and metadata (`aintercept/internal/events`)

| Where | What to add | Test |
|---|---|---|
| `endpoints.json` (the endpoint catalog, `catalog.go`) | Every endpoint the provider's clients call: its channel, and its status (`parsed`, `backlog` with what it carries, `ignored` with why and the shapes reviewed, or `counted` with why: `docs/COUNTED_ENDPOINTS.md`). It is each request's `calls.kind`; anything it doesn't name is `unknown` and sampled (`docs/SCHEMA_REPORT.md`). Then `make regen` (the API's copy). | `events/catalog_test.go` (`TestRequestChannel`), `api/tests/test_kind.py`. |
| `usage.go` | The model (from the body, or the path: `ModelFromPath`), the token counts (`UsageFromResponseBody`) and stop reason, for each response shape: JSON, event stream (each provider's final event), compressed. | `events/usage_test.go`, one case per field per shape. |
| `extproc/sse.go`, `extproc/tail.go`, `extproc/ws.go`, `wsframe` | Streaming framing, if the provider streams other than SSE or WebSocket. | `extproc/sse_test.go`, `extproc/tail_test.go`, `extproc/ws_test.go`. |
| `request_summary.go` (`SummarizeRequest`, `ProductOf`), `meta.go` (`clientHeaders`, `providerHeaders`) | Client and product detection; the client's identifying headers and the provider's response headers worth keeping (`ProviderOrgID`). | `events/meta_test.go`. |
| `clientevents.go`, `otlp.go` | The client's own analytics, if it sends any (`IsAnalyticsRequest`, `ClientEventsFromRequest`). | `events/clientevents_test.go`. |

## 5. The Interceptor

| Where | What to add | Test |
|---|---|---|
| `aintercept/internal/convo` (`formatOf` in `convo.go`, a parser per format, `reply.go`) | The Interceptor: the request and reply shapes of the provider's model endpoints, so OnRequest, OnReply and OnToolCall see them. | `convo/convo_test.go`, `convo/reply_test.go`, `convo/toolcalls_test.go`. |
| `aintercept/internal/events/options.go` (`APIOf`, `ProviderOf`), `aintercept/internal/interceptor/build.go`, `interceptor/v2/interceptor.proto` | The provider's `Provider` value and each of its APIs' `Api` value (by host and path; `make proto`), and the API's options: where its request sets each `Option` and where its response reports it (`RequestMetaFromBody` and `RequestMeta.Options`, `ResponseMeta.Options`), with a row in `docs/INTERCEPTOR.md`'s option table. | A corpus case per option the API carries (`corpusRequire` in `corpus_coverage_test.go` lists them per API), `events/options_test.go`. |
| `aintercept/internal/extproc/deny.go` | A refusal and an Error in the API's own error shape (HTTP body, headers, stream event, WebSocket message), so the client shows a sensible error. | `extproc/enforce_test.go`; `TestErrorShapesMatchCorpus` compares it to the API's captured error. |
| `aintercept/internal/e2e`, `test/interceptor/envoy.yaml`, `fixture/cmd/fixture/interceptor.go` | An end-to-end case through a real Envoy: the host in the Envoy config, the fixture serving the endpoint, a test in the Interceptor suite. | `make test-interceptor`. |

## 6. Pipeline, API and UI

What counts as a model call is defined in five places today. They must agree;
change all of them together (and make it one definition when you can):

- `aintercept/internal/canon/canon.go` `IsModelCall`
- `aintercept/internal/flush/flush.go` (uses `canon.IsModelCall`, and `agentCall`)
- `aintercept/internal/refresh/sql.go` `modelCall`, `agent`, `agentCall`
- `api/src/aintercept_api/drawer.py` `VISIBLE`
- `api/src/aintercept_api/sessionpages.py` `_MODEL_CALL`

Also:
- source and agent attribution: `refresh/sql.go` `agent`;
- the provider's UI states in `docs/ui/requirements.json`, with a story for
  each and a sample for each scenario (`make regen`; `docs/ui/BUILD_PLAN.md`).

## 7. Docs and tests

- `docs/TAXONOMY_<PROVIDER>.md`: every request kind and path the client sends,
  and what each lands as.
- A corpus case for each traffic shape ("The test rule" above), each shape
  added to `corpusShapes` in `internal/extproc/corpus_coverage_test.go`.
- A `docs/harness-parity.md` row for each client harness that uses the
  provider (what it sends, common / mapped / bespoke, what AIntercept shows).
- The provider lists in `README.md` and `docs/PRODUCTION.md`.
- A canon dataset for the API tests: `aintercept canon -src <capture> -raw
  <dir>`, then `canon -src <dir> -load <postgres>`.

## Provider done

A call through the proxy to the provider shows up with its model, its usage
and its identity, is recorded in the raw files and loaded into Postgres, and is
refused in the provider's own error shape in enforce mode: in `make verify`
and `make test-interceptor`, with every field covered by the test rule above
(`TestCorpusCoverage` passes with no gap of its own in `KNOWN_GAPS`).
