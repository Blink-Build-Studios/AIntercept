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
    audience: …          # /mcp's own proxy application's (below)
    sqlConcurrency: 4    # the tools' Postgres connections per API pod
    audit:               # the audit trail (below): on by default
      enabled: true
      failClosed: false
```

The chart refuses `api.mcp.enabled` without `api.auth`, even with
`allowUnauthenticated`. Outside the chart, set `AINTERCEPT_MCP_ENABLED=true` on
the API (and `AINTERCEPT_MCP_AUDIENCE`, `AINTERCEPT_MCP_SQL_CONCURRENCY`,
`AINTERCEPT_MCP_AUDIT_*` for the rest).

## Who can call it

`/mcp` is behind the API's own identity check (`api/src/aintercept_api/auth.py`):
the identity-aware proxy's signed assertion (signature, audience, issuer,
expiry) on every request, the same check every route has. There are no MCP
tokens of AIntercept's own.

With `api.mcp.audience` set (`AINTERCEPT_MCP_AUDIENCE`, one value or a list),
the MCP handler accepts only the assertions for that audience, and every other
route (the UI, `/api/v1`) only `api.auth.audience`'s. A UI session's assertion
can't reach `/mcp`, and one issued for `/mcp` can't read the UI's routes, even
for a request that reaches the API without passing the proxy. The API decides
by the route the request is dispatched to, not by how its path is spelled:
`/mcp/`, `//mcp`, `/%6dcp` or `/MCP` reach the MCP handler with `/mcp`'s
audience or not at all, and the handler checks the audience itself too. Clients
use `/mcp` exactly: `/mcp/` isn't the MCP handler but another route (a redirect,
or the UI), which refuses `/mcp`'s assertion.
Unset, every route accepts every `api.auth.audience`.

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
3. **Give `/mcp` its audience:** `api.mcp.audience` is the `/mcp` app's AUD
   tag, and `api.auth.audience` stays the UI app's alone. The same proxy, JWKS,
   header and issuer serve both. The chart refuses an audience in both lists.

```yaml
api:
  auth:
    audience: <the UI app's AUD tag>
  mcp:
    audience: <the /mcp app's AUD tag>
```

Listing both tags in `api.auth.audience` instead still works, but then each
app's tokens are accepted on the other's routes, and the narrower policy isn't
enforced by the API.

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
| `trace_call` | One call (`call_id`, or `correlation_id`: a WebSocket connection's, with its turns) across every stage: its `calls` row (identity, timing, outcome; no credential hash, address or client headers) and whether it's `open` (and `stale`), `ended` or `swept`; the observer's trail (`calls.trail` decoded: each phase, ms since the first row, end-of-stream flags, statuses, chunk counts and sizes; never a body or a header value); the `call_start` and `call_end` records (record and call identity, timing and outcome only: never `DetailJSON`, client or provider header values, `KeyHash` or `IP`); its raw file, member offset and length, and its rows counted by phase (`raw_read` shows them); the `call_start`'s own file and offset; and Envoy's line(s) for it, by its `envoy_id` in its pod's `envoy-log/` objects from its start to its end (an hour on if it's open) plus 3 minutes | One row by key; 200 turns; 3 raw files for the start; 300 log objects and 64 MB |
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

  S3 applies the shortest rule that matches an object. The reference
  Terraform modules' catch-all rule (`expire-raw-telemetry`,
  `retention_days`, 30 days by default) matches the trail too, so with them
  the trail lasts `retention_days`: raise it to the trail's retention, or
  replace the catch-all with per-prefix rules.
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
