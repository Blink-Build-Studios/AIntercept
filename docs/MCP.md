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
    audience: <the UI app's AUD tag>   # step 3 adds the /mcp app's
    issuer: https://<team>.cloudflareaccess.com
  mcp:
    enabled: true
```

The chart refuses `api.mcp.enabled` without `api.auth`, even with
`allowUnauthenticated`:

```
api.mcp.enabled serves every row and raw file: it needs api.auth (the identity-aware proxy's assertion check), whatever allowUnauthenticated says
```

**Outside the chart,** set `AINTERCEPT_MCP_ENABLED=true` on the API, with
`AINTERCEPT_AUTH_*` set. The API refuses to start with MCP on and neither the
identity check nor [the development token](#a-stack-with-no-proxy-the-development-token).
It also needs the Postgres store (`AINTERCEPT_PG_DSN`).

**Confirm it's on.** At startup the API logs one line for it, and one for the
identity check with the audiences it accepts:

```sh
kubectl -n <namespace> logs deploy/api | grep -E 'MCP server on /mcp|identity verification on'
# {"time": "…", "level": "INFO", "msg": "identity verification on", …, "header": "Cf-Access-Jwt-Assertion", "audience": "<aud>"}
# {"time": "…", "level": "INFO", "msg": "MCP server on /mcp", …, "auth": "identity"}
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

**c. Add its audience to `api.auth.audience`.** Each Access application signs
its assertions for its own audience (AUD) tag. The API must accept both the
UI's and the `/mcp` application's:

1. Copy the `/mcp` application's **Application Audience (AUD) Tag**: **Edit**
   on the application, then its settings (Cloudflare's
   [docs](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/)
   place it under **Additional settings**).
2. List both in the chart and upgrade:

   ```yaml
   api:
     auth:
       audience: [<the UI app's AUD tag>, <the /mcp app's AUD tag>]
   ```

   Outside the chart: `AINTERCEPT_AUTH_AUDIENCE=<ui aud>,<mcp aud>`.
3. Check the startup line from step 2 lists both.

The API accepts either audience on every path. What limits `/mcp` to the
smaller group is the `/mcp` application's policy, so keep the API reachable only
through Access (PRODUCTION.md §5d).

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

**It lists seven tools:** `sql`, `schema`, `raw_list`, `raw_read`,
`schema_samples`, `shape` and `catalog`.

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

## 6. Troubleshooting

**The chart won't render: "api.mcp.enabled serves every row and raw file: it
needs api.auth …".** Set `api.auth` (step 2).

**The API won't start.** Outside the chart, it says why:

- `AINTERCEPT_MCP_ENABLED serves every row and raw file: it needs identity
  verification (AINTERCEPT_AUTH_*) or, with no identity-aware proxy,
  AINTERCEPT_MCP_DEV_TOKEN`: set one of them.
- `AINTERCEPT_MCP_DEV_TOKEN is for a stack with no identity verification: unset
  it`: both are set; there's one way in, never two.
- `AINTERCEPT_MCP_DEV_TOKEN must be at least 32 characters`.
- `AINTERCEPT_MCP_ENABLED needs the Postgres store (AINTERCEPT_PG_DSN)`.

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
| `Audience doesn't match` | The `/mcp` application's AUD tag isn't in `api.auth.audience` | Add it (step 3c) |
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
`/mcp` application and drop its AUD tag from `api.auth.audience`.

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
| `sql` | One SQL statement | 500 rows, then `truncated`; 15 s |
| `raw_list` | The raw files of a UTC day (`YYYY-MM-DD`), or one hour (`HH`), paged by `after` | 1,000 keys a call |
| `raw_read` | One raw file's records. Optionally only a call's member (`offset`, `length`: `calls.raw_offset`, `raw_len`) or one `correlation_id`'s lines, paged by `skip`. A recorded body (`body_b64`) is decoded beside it (`body_text`) when it's text, plain or gzip/deflate; others stay encoded | 200 records; 64 KB a value; 64 MB an object |
| `schema_samples` | The observers' structure-only samples (keys and types, no values: `docs/SCHEMA_REPORT.md`) from a UTC hour `since` (`YYYY-MM-DDTHH`) to `until`, by `host`, a `path_contains` substring and a `reason` substring | 500 samples; 8 days a call |
| `shape` | One endpoint's schema samples (`host`, `method`, a `path_template`: `*` or `{name}` one segment, a final `**` the rest) from a UTC hour `since` to `until`, merged into a schema definition. JSON bodies: a JSON Schema (2020-12), each property's types with counts (`x-types`), presence (`x-presence`: seen in n of m; `required` when n = m) and string length buckets (`x-length`). Protobuf: the field tree by number, with the same counts and wire-type unions. SSE events, WebSocket messages and gRPC/Connect stream messages: a schema per type, and how many samples carried it. Also the samples read, their statuses, reasons and shape hashes, how many bodies were cut, and the endpoint's catalog entry. Structure only | 8 days (a longer window is cut to its last 8, with a note); 5,000 samples read, then `truncated` and a note |
| `catalog` | The endpoint catalog this build runs (`aintercept/internal/events/endpoints.json`): each endpoint's channel and status | |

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

**The object store:** `raw_list`, `schema_samples` and `shape` list keys,
and `schema_samples` and `shape` read whole objects under `schema-samples/`. On AWS, the API's
role then needs `s3:ListBucket` on the bucket for the `raw/` and
`schema-samples/` prefixes, and `s3:GetObject` on `schema-samples/` as well as
`raw/`.

**The API's AWS credentials** come from the AWS SDK's own chain (boto3): the
environment, EKS Pod Identity, IRSA, ECS, instance metadata or a profile. The
UI's raw view (a call's raw member) reads the store the same way. An
S3-compatible store (`AINTERCEPT_S3_ENDPOINT`) is read path style, with keys in
`AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY`.

**A failed tool call says why:** a Postgres error's SQLSTATE and message, the
object store's HTTP status and error code (e.g. `HTTP 403 AccessDenied`), which
credential source failed, or the argument that's wrong. It never includes a
credential or result data. An unexpected failure stays generic, with the
details in the API's log.

## Notes

- Results can name people and, with body capture on, carry what they wrote.
  Anything built from them that leaves the deployment (an issue, a PR, a
  report) carries no real identifiers. The skill's rules say so.
- The tools have no state. Each call is one connection, or one listing or read.
- With chatter retention on (`retention.chatterDays`, docs/PIPELINE.md §5.5), `calls` holds a chatter
  channel's rows only for the last `chatterDays`; their counts stay in `cred_minutes`, `cred_hours` and
  `cred_days` (the `r_` columns), and the raw files keep them all.
