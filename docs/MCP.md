# The MCP server

The API can serve an [MCP](https://modelcontextprotocol.io) server at `/mcp`.
Its tools read what the deployment has logged: Postgres, the observers' raw
files, the schema samples and the endpoint catalog. With them, an agent can find
what changed in the traffic and what AIntercept doesn't cover yet. The
`coverage-review` skill (`.claude/skills/coverage-review/`) is built on them.

AIntercept only exposes the data. How to use it is the skill's job.

**It's off by default.** It reads every row and every raw file, including
conversation content on deployments that record bodies.

This page takes an admin from "MCP is off" to "my agent is querying it", then
lists the tools. The steps:

1. [Decide who gets it](#1-decide-who-gets-it)
2. [Turn it on](#2-turn-it-on)
3. [Put `/mcp` behind its own Access application](#3-put-mcp-behind-its-own-access-application)
4. [Connect a client](#4-connect-a-client)
5. [Check it works](#5-check-it-works)
6. [Troubleshooting](#6-troubleshooting)
7. [Revoking access](#7-revoking-access)

For a laptop or a test stack with no identity-aware proxy, skip steps 3 and 4
and use [the development token](#a-stack-with-no-proxy-the-development-token).

## How a request is checked

`/mcp` is behind the API's own identity check (`api/src/aintercept_api/auth.py`):
the identity-aware proxy's signed assertion on every request (signature,
audience, issuer, expiry), the same check every route has. There are no MCP
tokens of AIntercept's own.

`/mcp` has an audience of its own (`api.mcp.audience`, step 3c): the MCP handler
accepts only assertions for it, and every other route (the UI, `/api/v1`) only
`api.auth.audience`'s. A UI session's assertion can't reach `/mcp`, and one
issued for `/mcp` can't read the UI's routes, even for a request that reaches
the API without passing the proxy. The API decides by the route the request is
dispatched to, not by how its path is spelled: `/mcp/`, `//mcp`, `/%6dcp` or
`/MCP` reach the MCP handler with `/mcp`'s audience or not at all, and the
handler checks the audience itself too. Clients use `/mcp` exactly: `/mcp/`
isn't the MCP handler but another route (a redirect, or the UI), which refuses
`/mcp`'s assertion. Without `api.mcp.audience`, every route accepts every
`api.auth.audience`.

An MCP client can't do a browser login, so the proxy has to act as an OAuth
server for it. Cloudflare Access does this with
[Managed OAuth](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/managed-oauth/):

- it answers an unauthenticated client with a `401` that points at its OAuth
  discovery metadata;
- it registers the client dynamically;
- it signs the person in through your identity provider in their browser;
- it then forwards each request to the API with the usual
  `Cf-Access-Jwt-Assertion`, which the API verifies like any other.

Its tokens are opaque and live 15 minutes by default. The client refreshes them
on its own, and Access re-checks the person against the policy on every refresh.

Other identity-aware proxies work the same way if they can act as an OAuth
server for MCP clients and forward their assertion. A deployment without such a
proxy needs the API to be an OAuth resource server itself; that isn't built yet.

## 1. Decide who gets it

**Give it to the same people who could read the database and the bucket.** The
tools read:

- every Postgres table, through `sql`: every person, credential, session and
  call;
- every raw file, through `raw_read`: with `interceptionMode: full`, what people
  sent and what came back.

**What the client sees, its model sees.** A client keeps results in its own
history. Claude's hosted apps (claude.ai, the desktop app) call the server from
Anthropic's infrastructure and keep the results in the conversation, so
choosing one of them sends the deployment's data there.

**You need:**

- a deployment with the API behind an identity-aware proxy, and `api.auth` set
  ([PRODUCTION.md §5d](PRODUCTION.md#5d-giving-people-the-ui-in-cluster-behind-an-identity-aware-proxy));
- on Cloudflare, rights to edit Access applications in the Zero Trust dashboard;
- the group (in your identity provider, or a list of emails) allowed to query
  everything;
- for the raw tools on AWS, the API's role with the object store reads in
  [The object store](#the-tools) below.

## 2. Turn it on

**The chart:**

```yaml
api:
  auth:                        # required: the chart refuses mcp without it
    jwtHeader: Cf-Access-Jwt-Assertion
    jwksUrl: https://<team>.cloudflareaccess.com/cdn-cgi/access/certs
    audience: <the UI app's AUD tag>
    issuer: https://<team>.cloudflareaccess.com
  mcp:
    enabled: true
    # audience: <the /mcp app's AUD tag>   # step 3c
    sqlConcurrency: 4    # the tools' Postgres connections per API pod
    audit:               # the audit trail (Audit, below): on by default
      enabled: true
      failClosed: false
```

The chart refuses `api.mcp.enabled` without `api.auth`, even with
`allowUnauthenticated`:

```
api.mcp.enabled serves every row and raw file: it needs api.auth (the identity-aware proxy's assertion check), whatever allowUnauthenticated says
```

**Outside the chart,** set `AINTERCEPT_MCP_ENABLED=true` on the API, with
`AINTERCEPT_AUTH_*` set (and `AINTERCEPT_MCP_AUDIENCE`,
`AINTERCEPT_MCP_SQL_CONCURRENCY` and `AINTERCEPT_MCP_AUDIT_*` for the rest). The
API refuses to start with MCP on and neither the identity check nor
[the development token](#a-stack-with-no-proxy-the-development-token). It also
needs the Postgres store (`AINTERCEPT_PG_DSN`), and for the audit trail, the
object store.

**Confirm it's on.** At startup the API logs one line for it, and one for the
identity check with the audiences it accepts:

```sh
kubectl -n <namespace> logs deploy/api | grep -E 'MCP server on /mcp|identity verification on'
# {"time": "…", "level": "INFO", "msg": "identity verification on", …, "header": "Cf-Access-Jwt-Assertion", "audience": "<aud>", "mcpAudience": "<mcp aud>"}
# {"time": "…", "level": "INFO", "msg": "MCP server on /mcp", …, "auth": "identity", "sqlConcurrency": 4, "audit": "on"}
```

Without the `MCP server on /mcp` line, MCP is off. A request to `/mcp` can't
tell you: with `api.auth` on, every path without a valid assertion gets the
same `401`.

## 3. Put `/mcp` behind its own Access application

Managed OAuth replaces the whole application's login redirect with a `401`. On
the UI's application that would break browser sign-in. So `/mcp` gets an Access
application of its own, with its own policy. Cloudflare's rule for paths: when
several cover a common root, the more specific one wins, so `<host>/mcp` is
governed by its own application and the UI's keeps the rest of `<host>`.

Cloudflare's dashboard changes; the labels below are from its docs as of this
writing. If one has moved, the linked pages have the current one.

**a. Create the application**
([Add a self-hosted application](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/)):

1. Go to **Zero Trust** > **Access controls** > **Applications** and select
   **Create new application**.
2. Select **Self-hosted and private**, then **Add public hostname**.
3. Enter the UI's hostname (**Subdomain** and **Domain**) and `mcp` as the
   **Path**.
4. Under **Access policies**, create a policy for this application: an Allow
   policy that includes only the group allowed to query everything. Access
   applications deny by default, so without a policy nobody gets in.
5. Choose the identity provider, as for the UI's application.
6. Select **Create**.

**b. Turn on Managed OAuth**
([Managed OAuth](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/managed-oauth/)):

1. In **Applications**, open the new application's menu (the three dots) and
   select **Edit**.
2. In the **Advanced settings** tab, turn on **Managed OAuth**.
3. Allow the redirect URIs of the clients you'll use (step 4). Access accepts a
   dynamically registered client only with one of these:

   | Client | Redirect URI it registers | Managed OAuth setting |
   |---|---|---|
   | Claude Code | `http://localhost:<port>/callback`, a new port each session (it also declares `127.0.0.1`) | **Allow localhost clients** and **Allow loopback clients** |
   | Codex CLI | `http://127.0.0.1:<port>/callback` by default | **Allow loopback clients** |
   | claude.ai, the Claude desktop app | `https://claude.ai/api/mcp/auth_callback` | Add it to **Allowed redirect URIs** |

   Allowing localhost or loopback lets any program on a person's machine be the
   client: they still sign in as themselves, and the policy still decides.
4. Optionally set **Access token lifetime** (how long a removed person keeps
   access, at most; default 15 minutes) and **Grant session duration** (how
   long before they sign in again). Cloudflare suggests 5 to 15 minutes and 1
   to 2 weeks for CLIs and agents.
5. Select **Save**.

**c. Give its audience to `api.mcp.audience`.** Each Access application signs
its assertions for its own audience (AUD) tag. The API accepts the `/mcp`
application's on `/mcp` only, and the UI's everywhere else:

1. Copy the `/mcp` application's **Application Audience (AUD) Tag**: **Edit**
   on the application, then its settings (Cloudflare's
   [docs](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/)
   place it under **Additional settings**).
2. Set it in the chart and upgrade. `api.auth.audience` stays the UI's
   alone; the same JWKS, header and issuer serve both:

   ```yaml
   api:
     auth:
       audience: <the UI app's AUD tag>
     mcp:
       audience: <the /mcp app's AUD tag>
   ```

   Outside the chart: `AINTERCEPT_MCP_AUDIENCE=<mcp aud>`. The chart and the
   API refuse an audience in both lists.
3. Check the startup line from step 2 shows it (`mcpAudience`).

The `/mcp` application's policy decides who gets in at the edge, and the API
enforces the split behind it (How a request is checked, above). Listing both
tags in `api.auth.audience` instead still works, but then each application's
tokens are accepted on the other's routes, and the narrower policy isn't
enforced by the API.

## 4. Connect a client

Each person adds the server once. The first connection opens their browser to
Access's sign-in; after that, tokens refresh on their own.

**Claude Code**
([MCP in Claude Code](https://code.claude.com/docs/en/mcp)):

```sh
claude mcp add --transport http aintercept https://<host>/mcp
# then, in Claude Code: /mcp, select aintercept, and sign in in the browser
# or, from a shell: claude mcp login aintercept   (--no-browser over SSH)
```

- `--scope user` makes it available in every project. Keep it out of a shared
  `.mcp.json` unless everyone with the repository should have it.
- Redirect: `http://localhost:<random port>/callback`. To pin the port (for a
  proxy that only takes listed redirect URIs), add `--callback-port <port>` and
  allow `http://localhost:<port>/callback`.
- With a proxy that doesn't register clients dynamically, register one yourself
  and add `--client-id <id>` (and `--client-secret`, which prompts for it).

**Codex CLI**
([Codex MCP docs](https://learn.chatgpt.com/docs/extend/mcp?surface=cli)):

```sh
codex mcp add aintercept --url https://<host>/mcp
codex mcp login aintercept          # --no-browser over SSH
```

Or in `~/.codex/config.toml`:

```toml
[mcp_servers.aintercept]
url = "https://<host>/mcp"
```

- Redirect: `http://127.0.0.1:<port>/callback` by default; `codex mcp add`
  prints the exact one. `mcp_oauth_callback_port` in `config.toml` pins the
  port.
- With a proxy that doesn't register clients dynamically, add
  `--oauth-client-id <id>` (and `--oauth-client-secret` for a confidential
  client; Codex saves it in `config.toml`).

**claude.ai and the Claude desktop app** (a custom connector:
[Add a connector by URL](https://claude.com/docs/connectors/custom/add-unlisted)):

1. Free, Pro, Max or Ultra: in the Connectors directory
   (`claude.ai/customize/connectors`), **Add**, then **Add custom connector**.
   Team or Enterprise: an Owner adds it in **Organization settings** >
   **Connectors**.
2. Enter `https://<host>/mcp` as the server URL and a name, `aintercept`.
3. For sign-in, choose **OAuth**. Keep the OAuth client option Claude selects
   (marked **Detected**). Select **Add**.
4. Each person selects **Connect** and signs in.

- Redirect: `https://claude.ai/api/mcp/auth_callback`.
- Claude connects from Anthropic's infrastructure, so `<host>` must be
  reachable from the internet on 443 (it is, through Cloudflare). A development
  token on `localhost` can't be reached this way.
- On Team or Enterprise, the connector shows in every member's list. Only the
  people the `/mcp` policy allows can sign in.

**Other clients:** any client that speaks MCP's streamable HTTP transport and
its OAuth authorization flow should work the same way: the server URL is
`https://<host>/mcp`, and its redirect URI has to be allowed in step 3b.

## 5. Check it works

**The client says it's connected.** In Claude Code:

```sh
claude mcp list            # aintercept: https://<host>/mcp - ✔ Connected
claude mcp get aintercept  # on a failure, an Issue: line says why
```

In Codex, `codex mcp list`. In Claude's apps, the connector shows as connected.

**It lists sixteen tools** ([the tools](#the-tools)): `sql`, `schema`,
`raw_list`, `raw_read`, `schema_samples`, `shape`, `catalog`, `config`,
`config_history`, `pipeline_status`, `open_calls`, `observer_stats`,
`envoy_stats`, `envoy_log`, `trace_call` and `workloads`.

**A first call.** Ask the agent to call `schema`, then to run this with `sql`
(calls in the last hour; `NOT synthetic` is what makes it use an index):

```sql
SELECT count(*) FROM calls
WHERE start_ns >= (extract(epoch FROM now() - interval '1 hour') * 1e9)::bigint
  AND NOT synthetic
```

Then a raw tool, `raw_list` for today's UTC date, to prove the object store
reads work.

**The API logged it, with who asked:**

```sh
kubectl -n <namespace> logs deploy/api | grep '"path": "/mcp"'
# {…, "msg": "request", …, "method": "POST", "path": "/mcp", "status": 200, …, "identity": "<email>"}
```

**And audited it** ([Audit](#audit)): one line per tool call on the API's
stdout, and the same record under `<prefix>/audit/mcp/` within seconds:

```sh
kubectl -n <namespace> logs deploy/api | grep '"msg": "mcp tool call"'
# {…, "msg": "mcp tool call", "identity": "<email>", "tool": "sql", …, "outcome": {"status": "ok"}, …, "spooled": true}
```

## 6. Troubleshooting

**The chart won't render: "api.mcp.enabled serves every row and raw file: it
needs api.auth …".** Set `api.auth` (step 2). The chart also refuses
`api.mcp.audience` without `api.auth`, an audience in both `api.auth.audience`
and `api.mcp.audience`, and `api.mcp.audit.enabled: false` without
`api.mcp.audit.acknowledgeNoAudit: true`.

**The API won't start.** Outside the chart, it says why:

- `AINTERCEPT_MCP_ENABLED serves every row and raw file: it needs identity
  verification (AINTERCEPT_AUTH_*) or, with no identity-aware proxy,
  AINTERCEPT_MCP_DEV_TOKEN`: set one of them.
- `AINTERCEPT_MCP_DEV_TOKEN is for a stack with no identity verification: unset
  it`: both are set; there's one way in, never two.
- `AINTERCEPT_MCP_DEV_TOKEN must be at least 32 characters`.
- `AINTERCEPT_MCP_ENABLED needs the Postgres store (AINTERCEPT_PG_DSN)`.
- `the MCP audit trail goes to the object store: the API has none configured`:
  set the object store, or turn the trail off (Audit, below).
- `AINTERCEPT_MCP_AUDIENCE and AINTERCEPT_AUTH_AUDIENCE share …`: each lists
  only its own application's audience.

**The client never gets to a sign-in page, or reports a redirect or HTML where
it expected a `401`.** The request reached an Access application without
Managed OAuth: without it, Access answers a non-browser client with a `302` to
its login page. Check that the `/mcp` application exists, its path is exactly
`mcp` on the UI's hostname, and Managed OAuth is on (step 3).

**Browser sign-in to the UI broke: the UI gets a `401` instead of the login
page.** Managed OAuth was turned on for the UI's application. Turn it off there;
it belongs only on the `/mcp` application.

**Sign-in fails before the browser opens, or at the redirect.** Access refused
to register the client: its redirect URI isn't allowed. Allow it in the `/mcp`
application's Managed OAuth settings (the table in step 3b). With a proxy that
doesn't register clients at all (no dynamic registration), register a client
there and give the client its ID (step 4).

**Sign-in works, then every call gets a `401` from the API.** The body is the
API's own:

```json
{"error": {"code": "unauthenticated", "message": "A valid identity assertion is required", "queryId": "q_…"}}
```

The API's log line for the request says why, in `authError`:

```sh
kubectl -n <namespace> logs deploy/api | grep '"path": "/mcp"' | grep authError
```

| `authError` | Cause | Fix |
|---|---|---|
| `Audience doesn't match` | The `/mcp` application's AUD tag isn't `api.mcp.audience` (or, without it, in `api.auth.audience`), or the client calls `/mcp/` rather than `/mcp` | Set it (step 3c); use `/mcp` exactly |
| `Invalid issuer` | `api.auth.issuer` isn't the team domain the assertion names | `https://<team>.cloudflareaccess.com` |
| `Unable to find a signing key that matches: …` | `api.auth.jwksUrl` is another team's | `https://<team>.cloudflareaccess.com/cdn-cgi/access/certs` |
| `missing Cf-Access-Jwt-Assertion` | The request didn't come through Access | Route the client through `<host>`, not the Service |

**Every call gets a `503` `identity_unavailable`.** The API can't fetch the
proxy's signing keys from `api.auth.jwksUrl`; it fails closed. Check the API's
egress to it.

**A tool call fails.** The error says why (`isError` in the result, its text
starting `Error executing tool <name>:`):

| Message | Fix |
|---|---|
| `object store: HTTP 403 AccessDenied` | The API's role needs `s3:ListBucket` for the `raw/` and `schema-samples/` prefixes and `s3:GetObject` on both ([the object store](#the-tools)) |
| `object store credentials: …` | The AWS SDK's chain found no credentials for the API (Pod Identity, IRSA, keys) |
| `this deployment's API has no object store configured` | Set the API's object store (`AINTERCEPT_S3_BUCKET` or the chart's object store values) |
| `query canceled after 15000 ms: …` | Narrow the query: on `calls`, add `NOT synthetic` to a `start_ns` range |
| `postgres <SQLSTATE>: …` | Postgres's own error, e.g. `25006: cannot execute DELETE` (the tools only read) |
| `busy: this API pod is already running 4 MCP queries; …` | Every Postgres slot of the pod is taken (`api.mcp.sqlConcurrency`): retry in a few seconds |
| `object over 67108864 bytes: …` | `raw_read` of a whole object over 64 MB: read a call's range (`offset`, `length`) |
| `the call's audit record couldn't be written, …` | `api.mcp.audit.failClosed` is on and the spool refused the record: the API's log has an `ALARM mcp audit` line saying why |

## 7. Revoking access

**Take the person out of the `/mcp` application's policy** (or out of the
group it includes). Access re-checks the policy when the client refreshes its
token, so their access ends when the current access token expires: within the
**Access token lifetime** (15 minutes by default).

**To cut everyone off at once,** Access has **Revoke existing tokens** on the
application, and **Action** > **Revoke** on a user in **Team & Resources** >
**Users**
([session management](https://developers.cloudflare.com/cloudflare-one/access-controls/access-settings/session-management/)).
Cloudflare's docs don't say whether these end Managed OAuth tokens early, so
count on the token lifetime as the bound.

**On the person's machine,** `claude mcp logout aintercept` (or
`codex mcp logout aintercept`) clears the stored tokens; removing the server
with `claude mcp remove` deletes them too. That's tidiness, not revocation: the
policy is what decides.

**To turn MCP off,** set `api.mcp.enabled: false` and upgrade, then delete the
`/mcp` application and unset `api.mcp.audience`.

## A stack with no proxy: the development token

For a laptop or a test stack, set `AINTERCEPT_MCP_DEV_TOKEN` (at least 32
characters) and send it as `Authorization: Bearer <token>`. The API refuses to
start with neither the identity check nor the token, and with both: there's one
way in, never two.

The API reads them when it starts. Locally, `make up` passes its environment to
the API it starts, and starts it only if it isn't running: stop it first
(`make down`) if it is.

```sh
export AINTERCEPT_MCP_ENABLED=true
export AINTERCEPT_MCP_DEV_TOKEN="$(openssl rand -hex 32)"
make up
```

Connect:

```sh
claude mcp add --transport http aintercept http://localhost:8787/mcp \
  --header "Authorization: Bearer $AINTERCEPT_MCP_DEV_TOKEN"
codex mcp add aintercept --url http://localhost:8787/mcp \
  --bearer-token-env-var AINTERCEPT_MCP_DEV_TOKEN
```

Or check it by hand. Without the token it's a `401` with
`{"error":{"code":"unauthenticated","message":"A valid MCP token is required"}}`;
with it, the tool list:

```sh
curl -s http://localhost:8787/mcp \
  -H 'Accept: application/json, text/event-stream' -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $AINTERCEPT_MCP_DEV_TOKEN" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
```

## The tools

Every tool only reads.

| Tool | What it reads | Limits |
|---|---|---|
| `schema` | The tables, their comments, and their columns (type, nullable, comment) | |
| `sql` | One SQL statement | 500 rows, then `truncated`; 15 s; per API pod, 4 at once (`api.mcp.sqlConcurrency`, with every other tool's Postgres connection): a call waits 2 s for one, then gets `busy`, retry |
| `raw_list` | The raw files of a UTC day (`YYYY-MM-DD`), or one hour (`HH`), paged by `after` | 1,000 keys a call |
| `raw_read` | One raw file's records. Optionally only a call's member (`offset`, `length`: `calls.raw_offset`, `raw_len`) or one `correlation_id`'s lines, paged by `skip`. A recorded body (`body_b64`) is decoded beside it (`body_text`) when it's text, plain or gzip/deflate; others stay encoded | 200 records; 64 KB a value; 64 MB an object or a range, refused by its size before it's read, and read through a bounded stream |
| `schema_samples` | The observers' structure-only samples (keys and types, no values: `docs/SCHEMA_REPORT.md`) from a UTC hour `since` (`YYYY-MM-DDTHH`) to `until`, by `host`, a `path_contains` substring and a `reason` substring | 500 samples; 8 days a call |
| `shape` | One endpoint's schema samples (`host`, `method`, a `path_template`: `*` or `{name}` one segment, a final `**` the rest) from a UTC hour `since` to `until`, merged into a schema definition. JSON bodies: a JSON Schema (2020-12), each property's types with counts (`x-types`), presence (`x-presence`: seen in n of m; `required` when n = m) and string length buckets (`x-length`). Protobuf: the field tree by number, with the same counts and wire-type unions. SSE events, WebSocket messages and gRPC/Connect stream messages: a schema per type, and how many samples carried it. Also the samples read, their statuses, reasons and shape hashes, how many bodies were cut, and the endpoint's catalog entry. Structure only | 8 days (a longer window is cut to its last 8, with a note); 5,000 samples read, then `truncated` and a note |
| `catalog` | The endpoint catalog this build runs (`aintercept/internal/events/endpoints.json`): each endpoint's channel and status | |
| `config` | The configuration in force: the chart's configuration view (the `aintercept-config-view` ConfigMap, at `AINTERCEPT_CONFIG_VIEW`). What is intercepted (each allowlisted host's route, probe and enforce scope; removed built-in providers; override mode), what is recorded (interception mode, body buffer, sampling, raw files, limits, retention), how identity is resolved, what the Interceptor does, the pipeline's settings; `release`, `chart`, `revision`, `rendered_at`; the settings left out by design and why (`not_exposed`). Never a secret: a secret's presence is a boolean. With no view, it says so | One small document |
| `config_history` | The deploys that changed the view or an image (`config_history`), from `since` to `until` (UTC day, hour or minute; `until` takes in its whole unit), newest first: release, chart, revision, images, schema version, and a diff against the deploy before (added, removed and changed settings by path, old and new values). Says when the window starts before the first row | 200 entries, then `truncated`; the last 30 days by default |
| `pipeline_status` | Whether the data is current: the newest call, raw file loaded and record, and their lag; the ingest queue (unloaded files, the oldest, quarantined); the refresh queue (dirty rows by kind, the oldest one's age); the schema version and whether this API reads it; retention (the oldest call held, `retention.days`); the calls with a start and no end, by kind, and how many are stale | Index endpoints, and counts capped at 100,000 (then `capped`); 15 s |
| `open_calls` | The calls with a start and no end, among those that started from `since` to `until` (not probes), grouped by `group_by` (`host`, `kind`, `path`: two segments, ids cut; `pod`: the observer that recorded the start): started, ended, swept, open (young, or stale past 15 minutes, 2 hours for a WebSocket turn), open by age, the ended ones' mean duration, `expected_in_flight` (Little's law) and `leak_share` | 24 hours a call (the last hour by default); 200 groups, then `truncated`; 15 s |
| `observer_stats` | Each observer pod's latest summary at `at` (default now), which it writes every 60 s under `observer-stats/`: its `/stats` (identity outcomes by resolver, credentials no resolver takes, recent failures with hint, client, route and status, never a token; the Interceptor's delivered, decided, failed, unparsed and not-applied counts; dropped records, the spool, the memory budget) and its path probe's per-host `ok`, `mode` and status. A pod with no summary for 5 minutes is marked `stale`, not dropped; `totals` sums the fresh pods | 50 pods; the hour before `at` |
| `envoy_stats` | Each proxy pod's Envoy counters and gauges from the same summaries, by name `prefix` and `pod`: only `ext_proc.*`, each cluster's `upstream_rq_*` and `upstream_cx_*`, and each listener's `downstream_rq_*` and `downstream_cx_*` (resets and timeouts: Envoy's response flags, counted); `totals` over the fresh pods | 50 pods, 5,000 stats, then `truncated` |
| `envoy_log` | Envoy's access-log lines, newest first, that Envoy logged (at each request's end) from `since` to `until`, by `host` (the `:authority`), `path_prefix`, `status` (codes or classes: `502,4xx`; `0`: no response), `response_flags` (`UC,URX`, or `any`), `protocol`, `pod` and `listener`. Each line has the stdout access log's fields only (start time, method, path without its query string, protocol, status, response flags, bytes received and sent, duration, the upstream's service time, `x-forwarded-for`, the downstream address, user agent, the client's own `x-request-id`, authority, upstream host), plus `envoy_id` (the id Envoy gave the request), `listener`, `pod`, and `call_id`: its `calls` row, by `envoy_id` (`null`: the observer recorded no call for it) | The last 15 minutes by default, 6 hours a call; 500 lines, 300 objects and 64 MB read, then `truncated` and a note; its `calls` lookup under `sql`'s 15 s |
| `trace_call` | One call (`call_id`, or `correlation_id`: a WebSocket connection's, with its turns) across every stage: its `calls` row (identity, timing, outcome; no credential hash, address or client headers) and whether it's `open` (and `stale`), `ended` or `swept`; the observer's trail (`calls.trail` decoded: each phase, ms since the first row, end-of-stream flags, statuses, chunk counts and sizes, and how a call that didn't complete ended; never a body or a header value); the `call_start` and `call_end` records (record and call identity, timing and outcome only: never `DetailJSON`, client or provider header values, `KeyHash` or `IP`); its raw file, member offset and length, and its rows counted by phase (`raw_read` shows them); the `call_start`'s own file and offset; and Envoy's line(s) for it, by its `envoy_id` in its pod's `envoy-log/` objects from its start to its end (an hour on if it's open) plus 3 minutes | One row by key; 200 turns; 3 raw files for the start; 300 log objects and 64 MB |
| `workloads` | Each component's pods (ready containers, restarts, each container's state, last termination reason and exit code, image digest, age), its Deployment or StatefulSet (desired, ready and updated replicas, the rollout's replica sets: revision, images), the chart and app versions in force, and the namespace's warning events of the last `events_minutes`. Never a pod's spec, env or logs. Outside Kubernetes, it says it's unavailable | 500 pods, 50 events |

**How `sql` stays read-only:**
- It runs in a `READ ONLY` transaction that's always rolled back.
- It runs as the API's login, which can only `SELECT`.
- It runs on a connection of its own, closed afterwards, so its settings never
  reach the API's pool.
- It's prepared, so Postgres refuses a second statement.
- It has a statement timeout and a row cap.

Results are JSON. Timestamps are Unix nanoseconds, as the tables have them.

**Time windows on `calls`:** add `NOT synthetic` to a `start_ns` range
(`WHERE start_ns >= … AND NOT synthetic`), with bigint bounds. The B-tree
indexes on `start_ns` alone are partial (`WHERE NOT synthetic` among them), and
the unconditional one is BRIN, which rows loaded out of time order turn into a
scan: without it the query runs into the statement timeout. The server's
instructions, the timeout's message and the `schema` comments say so.

**The `schema` comments** say what each table holds (a fact or a rollup, and
what it answers), what each column means and which are indexed: migration
`0007_schema_comments.sql`, mirrored in `schema.sql`. Every table has one, and
every column of the tables an investigation starts from (`COMMENTED` in
`api/tests/test_mcp.py`, which fails on a column without one).

**The object store:** `raw_list`, `schema_samples`, `shape`, `observer_stats`,
`envoy_stats`, `envoy_log` and `trace_call` list keys, and read whole objects
under `schema-samples/`, `observer-stats/` and `envoy-log/` (and `trace_call`
whole raw files under `raw/`). On AWS, the API's role then needs
`s3:ListBucket` on the bucket for the `raw/`, `schema-samples/`,
`observer-stats/` and `envoy-log/` prefixes, and `s3:GetObject` on
`schema-samples/`, `observer-stats/` and `envoy-log/` as well as `raw/`. The
observers write `observer-stats/` and `envoy-log/` with the `s3:PutObject`
they already have on the prefix.

**The API's AWS credentials** come from the AWS SDK's own chain (boto3): the
environment, EKS Pod Identity, IRSA, ECS, instance metadata or a profile. The
UI's raw view (a call's raw member) reads the store the same way. An
S3-compatible store (`AINTERCEPT_S3_ENDPOINT`) is read path style, with keys in
`AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY`.

**A failed tool call says why:** a Postgres error's SQLSTATE and message, the
object store's HTTP status and error code (e.g. `HTTP 403 AccessDenied`), which
credential source failed, the Kubernetes API's HTTP status (never its message),
or the argument that's wrong. It never includes a
credential or result data. An unexpected failure stays generic, with the
details in the API's log.

### Where the runtime tools read from

The API never reaches the proxy pods, and gains no path to them: everything
the runtime tools show is in Postgres, the object store or the Kubernetes
API.

- **`config`:** the chart renders the view through one helper,
  `aintercept.configView` (`deploy/helm/aintercept/templates/_configview.tpl`),
  into the `aintercept-config-view` ConfigMap, which the API and the workers
  mount read-only. Deny by default: every `values.yaml` key is either exposed
  or listed as excluded with its reason (`coverage.json`, `not_exposed`), and
  the chart tests fail on a new key that's neither
  (`TestConfigViewCoversEveryValue`) and on any secret reaching the ConfigMap
  (`TestConfigViewHoldsNoSecret`). Outside the chart, point
  `AINTERCEPT_CONFIG_VIEW` at a `config.json`.
- **`config_history`:** a table the workers write at start (migration 0012),
  when the view's settings (less `revision` and `rendered_at`) or the image
  refs the chart gives them (`AINTERCEPT_IMAGE_AINTERCEPT`,
  `AINTERCEPT_IMAGE_API`) differ from the newest row: one row per real change,
  never per restart. A changed view rolls the workers (`checksum/config-view`),
  so each change is recorded. It's never pruned (a row per deploy), but a
  database reset (`aintercept pg reset`, a `-- reset` migration) empties it.
- **`pipeline_status`, `open_calls`:** Postgres, through the API's read-only
  login, in a `READ ONLY` transaction with `sql`'s timeout. Their reads are
  bounded in `docs/PIPELINE.md` §6.4.
- **`observer_stats`, `envoy_stats`:** each observer writes a summary every
  60 s (`OBSERVER_STATS_SUMMARY_SECONDS`) to
  `<prefix>/observer-stats/<YYYY-MM-DD>/<HH>/<MMSS>-<pod>.json`: its `/stats`
  document (without the Interceptor's endpoint), its path probe's results, and
  its own Envoy's stats, read from Envoy's admin endpoint inside the pod
  (`127.0.0.1:9901`) and kept only if they match the allowlist above. The API
  reads the newest per pod from the hour before `at`. The bucket's lifecycle
  rule expires them with the schema samples.
- **`envoy_log`:** each proxy pod's Envoy sends every request's access-log
  entry to the observer in its pod over Envoy's gRPC access-log service (on
  localhost, the observer's gRPC server, beside the stdout line Envoy still
  writes). The observer keeps the stdout line's fields only, the path without
  its query string, plus the request's Envoy id, the listener and the pod, and
  writes them every 60 s (`OBSERVER_ENVOY_LOG_SECONDS`) to
  `<prefix>/envoy-log/<YYYY-MM-DD>/<HH>/<MMSSmmm>-<pod>.ndjson.gz`
  (docs/PIPELINE.md §2.3). The API cuts each line to the same allowlist again.
  The bucket's lifecycle expires them with the raw files (the Terraform
  modules' `expire-envoy-log` rule, `raw_retention_days`): days, not the hour
  a busy pod's kubelet log keeps.
- **The Envoy id:** the first HTTP filter on each of Envoy's connection
  managers stores a random UUID in the request's filter state (never a
  header), the ext_proc filters send it to the observer, which records it on
  the call (`calls.envoy_id`), and the access log carries it: a line joins to
  its call. The upstream receives exactly what the client sent, a client's own
  `x-request-id` included (`e2e/envoylog_test.go`, on both listeners).
- **`trace_call`:** Postgres (the row by key), the call's member in its raw
  file (one ranged GET), its pod's raw files around its start (at most three,
  for its `call_start`), and its pod's `envoy-log/` objects. The trail is the
  observer's, recorded on the call's records (docs/PIPELINE.md §2.1, "The
  trail").
- **`workloads`:** the Kubernetes API, as the API's own ServiceAccount, through
  a namespaced Role the chart renders only with `api.mcp.enabled`
  (`templates/api-rbac.yaml`): `get` and `list` on `pods` and `events`, and on
  `deployments`, `replicasets` and `statefulsets` (`apps`). Nothing else: no
  secrets or configmaps, no `pods/exec`, `/log`, `/attach` or `/portforward`,
  no `serviceaccounts/token`, no write verb, no ClusterRole
  (`TestAPIRoleIsReadOnly` fails on a widening). None of these lets the API
  create a pod, read a secret or bind a role, so it can't raise its own
  access. Only the API's pod mounts a ServiceAccount token, and only with MCP
  on; every other pod has `automountServiceAccountToken: false`. The tool
  reads pods' status only. Secrets only ever live in Secrets, which the Role
  can't read: no secret's value is ever in a pod spec (`TestNoSecretInAPodSpec`).

## Audit

Every tool call is recorded, success or failure: who ran which tool, with
which arguments, when, and how much came back. Never what came back: a record
holds no result rows, record contents, bodies or sample skeletons
(`api/src/aintercept_api/audit.py`; `api/tests/test_mcp_audit.py` puts a
sentinel in each and checks no record holds it).

### The record

One JSON object per call, written when the call ends (a call whose client
went away is recorded too, as `cancelled`):

| Field | |
|---|---|
| `at`, `duration_ms` | When the call started (UTC); how long it took |
| `identity` | The verified assertion's `email`, else its `sub` (the request log's `identity`). With the development token, `dev-token`: such a stack can't tell people apart |
| `identity_claims` | The assertion's `iss`, `aud`, and its `sub` and `identity_nonce` when present, for joining the proxy's own logs |
| `session` | `mcp_session_id` (the `Mcp-Session-Id` header, if any), `request_id` (the JSON-RPC id) and `query_id`: the API's query id, the request log's `queryId` and the `X-Query-Id` header |
| `client` | The MCP client's `name` and `version` when it sends them, and its `user_agent` |
| `tool` | The tool's name, as called (an unknown one too) |
| `arguments`, `arguments_truncated` | The arguments as given. A string longer than 16 KB (`sql`'s statement, say) is cut there, and its name listed in `arguments_truncated` |
| `outcome` | `status`: `ok`, `error`, `refused` (a limit: the `busy` cap, an object's size, a window; a key outside `raw/`), `timeout` (the statement timeout) or `cancelled`; and for a failure, `error` (its class) and either `sqlstate` (Postgres', never its message, which can quote a row's value) or `message` (the error's first line) |
| `result_size` | `bytes` returned, each list's length (`rows`, `records`, `files`, `samples`, `lines`, …), `truncated` / `more`, and counts such as `files_read` |
| `objects_read`, `objects_read_count` | The object keys the call read (the first 100), and how many. A raw file's key names its observer pod and hour, so this says whose data was read |

### Where it goes

- **The object store:** `<prefix>/audit/mcp/<YYYY-MM-DD>/<HH>/<pod>-<seq>.ndjson.gz`,
  one gzip'd NDJSON object per batch (`<seq>` is the batch's first record's
  Unix nanoseconds and a counter; the hour is that record's). Each record is
  appended to a spool in the pod first (an `emptyDir`,
  `api.mcp.audit.spoolSizeLimit`), and the spool is uploaded every 5 seconds
  and when the API stops. While the store refuses it, the batches wait in the
  spool and go up once it takes them again; a container restart uploads what
  the last one left.
- **Stdout:** one structured line per call, `"msg": "mcp tool call"`, with the
  same fields and `spooled` (whether the spool took it), for log pipelines.
- **Failures:** a record that can't be spooled, and an upload that fails, are
  counted and logged as `ALARM mcp audit: …` (an upload failure once a minute
  while it lasts). By default the call still succeeds: the trail never takes
  the tools down. With `api.mcp.audit.failClosed: true`, a call whose record
  can't be spooled returns an error instead of its result.
- **No MCP tool reads `audit/`.** `raw_read` takes keys under `raw/` only (a
  key with `..` in it is refused), and the tools' view of the object store
  refuses to read, size or list anything under `<prefix>/audit/`.

### Turning it off

`api.mcp.audit.enabled` is `true` whenever MCP is on. Setting it `false` needs
`api.mcp.audit.acknowledgeNoAudit: true` (outside the chart,
`AINTERCEPT_MCP_AUDIT_ENABLED=false` needs
`AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT=true`), and the API logs a warning
at start. A caller can't turn it off.

### The API's role, and keeping the trail

The API's role may add objects under `<prefix>/audit/mcp/`, and never read,
delete or overwrite them. With MCP on, its object-store access is exactly
this (`<bucket>` and `<prefix>` are yours):

<!-- audit-role -->
```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "ReadTelemetry",
      "Effect": "Allow",
      "Action": "s3:GetObject",
      "Resource": [
        "arn:aws:s3:::<bucket>/<prefix>/raw/*",
        "arn:aws:s3:::<bucket>/<prefix>/schema-samples/*",
        "arn:aws:s3:::<bucket>/<prefix>/observer-stats/*",
        "arn:aws:s3:::<bucket>/<prefix>/envoy-log/*"
      ]
    },
    {
      "Sid": "ListTelemetry",
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::<bucket>",
      "Condition": {
        "StringLike": {
          "s3:prefix": [
            "<prefix>/raw/*",
            "<prefix>/schema-samples/*",
            "<prefix>/observer-stats/*",
            "<prefix>/envoy-log/*"
          ]
        }
      }
    },
    {
      "Sid": "AppendTheMcpAuditTrail",
      "Effect": "Allow",
      "Action": "s3:PutObject",
      "Resource": "arn:aws:s3:::<bucket>/<prefix>/audit/mcp/*"
    }
  ]
}
```
<!-- audit-role -->

`s3:GetObject` also allows the `HEAD` that `raw_read` checks an object's size
with. The API writes each key once (the pod and the batch name it), so
`s3:PutObject` never overwrites in practice; to make an overwrite or a
deletion by anyone visible, keep the trail in versioned, locked storage:

- **Versioning and a lifecycle rule:** turn on the bucket's versioning (an
  overwrite or a delete then keeps the old version) and expire the trail on
  its own schedule, for example a year:

  ```json
  {
    "ID": "keep-mcp-audit",
    "Status": "Enabled",
    "Filter": { "Prefix": "<prefix>/audit/mcp/" },
    "Expiration": { "Days": 365 },
    "NoncurrentVersionExpiration": { "NoncurrentDays": 365 }
  }
  ```

  The reference Terraform modules (`deploy/terraform/aws`, `digitalocean`)
  have this rule, without the versioning: `expire-mcp-audit` on
  `<prefix>/audit/`, `audit_retention_days` (365 by default). S3 and Spaces
  apply the shortest expiration that matches an object, so the modules have
  no catch-all rule: each prefix the system writes (`raw/`,
  `schema-samples/`, `observer-stats/`, `envoy-log/`) has its own rule with
  `retention_days`, and no rule but `expire-mcp-audit` matches `audit/`
  (`scripts/terraform_lifecycle_test.py` checks both). A bucket managed
  elsewhere needs the same: a rule that expires the whole bucket, or the
  whole `<prefix>/`, cuts the trail to its days.
- **Tamper-evident: Object Lock.** Its default retention covers a whole
  bucket, and the raw files must expire on time, so lock the trail in a
  bucket of its own: replicate `<prefix>/audit/mcp/` (S3 Replication, a
  prefix filter) to an audit bucket with Object Lock in compliance mode and a
  default retention of, say, 365 days. Nobody, the account's root included,
  can delete or overwrite a locked version before then.

### Reading it

The trail is NDJSON, so anything that reads JSON lines reads it. With DuckDB
(its `httpfs` extension and your credentials):

```sql
SELECT at, identity, tool, outcome.status, result_size, arguments
FROM read_json_auto('s3://<bucket>/<prefix>/audit/mcp/2026-12-*/*/*.ndjson.gz')
WHERE identity = '<email>'
ORDER BY at;
```

Athena reads it with a JSON SerDe table over `<prefix>/audit/mcp/`,
partitioned by the date and hour in the key.

- **To the request log:** a record's `session.query_id` is the request log's
  `queryId` for the same request (`"msg": "request"`, `path` `/mcp`).
- **To Postgres' log:** each Postgres connection a call opens is named for it:
  `application_name = 'aintercept-mcp:<query id>'`. With the API login's
  statements logged (`ALTER ROLE <api login> SET log_statement = 'all'`) and
  `%a` in `log_line_prefix` (RDS's default has it), every statement an MCP
  call ran carries its query id, so it joins the audit record, and through it
  the identity, without matching timestamps. The UI's own queries never have
  the prefix.

## Notes

- Results can name people and, with body capture on, carry what they wrote.
  Anything built from them that leaves the deployment (an issue, a PR, a
  report) carries no real identifiers. The skill's rules say so.
- The tools have no state. Each call is one connection, or one listing or read
  (`observer_stats` and `envoy_stats`: two hours' listings and a read per pod;
  `envoy_log`: the window's hours' listings and up to 300 reads; `trace_call`:
  one connection, a ranged read, three hours' listings of one pod's raw files
  and up to three reads, and its window's `envoy-log/` listings and reads;
  `workloads`: five lists).
- With chatter retention on (`retention.chatterDays`, docs/PIPELINE.md §5.5), `calls` holds a chatter
  channel's rows only for the last `chatterDays`; their counts stay in `cred_minutes`, `cred_hours` and
  `cred_days` (the `r_` columns), and the raw files keep them all.
