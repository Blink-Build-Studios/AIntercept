# The MCP server

The API can serve an [MCP](https://modelcontextprotocol.io) server at `/mcp`.
Its tools read what the deployment has logged: Postgres, the observers' raw
files, the schema samples and the endpoint catalog. With them, an agent can find
what changed in the traffic and what AIntercept doesn't cover yet. The
`coverage-review` skill (`.claude/skills/coverage-review/`) is built on them.

AIntercept only exposes the data. How to use it is the skill's job.

**It's off by default.** It reads every row and every raw file, including
conversation content on deployments that record bodies. Give it to the same
people who could read the database and the bucket.

## Enabling it

The chart:

```yaml
api:
  auth: { jwtHeader: …, jwksUrl: …, audience: …, issuer: … }   # required
  mcp:
    enabled: true
```

The chart refuses `api.mcp.enabled` without `api.auth`, even with
`allowUnauthenticated`. Outside the chart, set `AINTERCEPT_MCP_ENABLED=true` on
the API.

## Who can call it

`/mcp` is behind the API's own identity check (`api/src/aintercept_api/auth.py`):
the identity-aware proxy's signed assertion (signature, audience, issuer,
expiry) on every request, the same check every route has. There are no MCP
tokens of AIntercept's own.

### Behind Cloudflare Access: managed OAuth

Cloudflare Access can be the OAuth authorization server for MCP clients
([Managed OAuth](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/managed-oauth/)).
It serves the discovery metadata and the 401, registers clients dynamically, and
signs people in through your identity provider. Each request then reaches the
API with the usual `Cf-Access-Jwt-Assertion`, which the API already verifies.

1. **Give `/mcp` its own Access application** (self-hosted, `<host>/mcp`), with
   **Managed OAuth** on. Managed OAuth replaces the whole application's login
   redirect with a 401, so turning it on for the UI's application would break
   browser sign-in.
2. **Give it its own policy:** for example, only the group allowed to query
   everything. Access re-checks the policy on every token refresh.
3. **Accept its audience as well as the UI's:** `api.auth.audience` takes a list
   (`AINTERCEPT_AUTH_AUDIENCE` comma-separated).

```yaml
api:
  auth:
    audience: [<the UI app's AUD tag>, <the /mcp app's AUD tag>]
```

Other identity-aware proxies work the same way if they can act as an OAuth
server for MCP clients and forward their assertion. A deployment without such a
proxy needs the API to be an OAuth resource server itself; that isn't built yet.

### Connecting Claude Code

```sh
claude mcp add --transport http aintercept https://<host>/mcp
# then /mcp in Claude Code: the browser sign-in; tokens refresh on their own
```

If the authorization server doesn't allow dynamic registration, register a
client yourself and use `--client-id`, `--client-secret` and `--callback-port`.
The redirect URI is `http://localhost:<port>/callback`.

### A stack with no proxy: the development token

For a laptop or a test stack, set `AINTERCEPT_MCP_DEV_TOKEN` (at least 32
characters) and send it as `Authorization: Bearer <token>`. The API refuses to
start with neither the identity check nor the token, and with both: there's one
way in, never two.

```sh
claude mcp add --transport http aintercept http://localhost:8787/mcp \
  --header "Authorization: Bearer $AINTERCEPT_MCP_DEV_TOKEN"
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
