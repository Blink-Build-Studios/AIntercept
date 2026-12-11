# Data pipeline (v9)

**Status:** proposed, for the owner's review. Nothing is built on it until the
owner approves it. It replaces v8 (in git history at `8f1c6b8`).

## The design, in the owner's words

1. Ingest the data.
2. Do a minor amount of transformation.
3. Insert the data into the database.
4. Keep the raw data in S3.
5. Point back to S3 from the database.
6. Put the right indexes on the database.
7. Precompute rollups by running queries on the database and saving the
   results.

Everything below is one of those seven points. Anything that isn't one of them
doesn't get built without the owner's yes, asked as its own question.

## Rules

- **Postgres and S3 hold the data; processes don't.** The only things held in
  memory are what the observer needs to assemble traffic it's still seeing (a
  call's rows until it ends, an analytics batch until it's released), its
  write buffer, and the one file a worker is loading. No state engine, journal, snapshot,
  warm cache, byte cap or per-key ownership.
- **One row per fact.** No copies of a fact in a second table. Rollups are
  results computed from facts, stored in their own tables.
- **Rollups never write fact rows.** Facts are written only by ingest. That
  keeps ingest and rollups from ever waiting on each other's locks.
- **A batch's cost follows the batch.** Inserting a batch and refreshing what
  it touched reads the batch's rows plus bounded neighbours (one minute's rows,
  one prompt's calls, one session's hour rows), never a session's or person's
  raw facts.
- **A page load does reasonable work:** indexed reads over what's on screen,
  tens to a few hundred rows. Anything that would aggregate thousands of rows
  reads a rollup. Each page's bound is in §6.
- **Don't break what's shipped.** The UI, the API's response models and the data
  on every page stay the same, except the differences the owner approves by
  name (§8).

## 1. What runs

| Workload | What it does | Scales on |
|---|---|---|
| `envoy` pod (Envoy + observer), unchanged deployment | Envoy hands each transaction to the Go observer over ext_proc. The observer redacts it and streams it to S3 in buffered files. No database connection | CPU (as today) |
| `certsvc`, unchanged | Leaf certificates for interception | — |
| `worker` Deployment (same binary; replaces `rollup`) | Lists new raw files, loads each into Postgres in one transaction, refreshes dirty rollup rows; one of them also lists files, sweeps open calls and runs retention | Age of the oldest unloaded file or dirty row (KEDA) |
| `api` Deployment (Python), unchanged deployment | Pages: indexed reads plus today's response shaping | CPU (as today) |
| `postgres` StatefulSet, unchanged | The data | — |

No new services and no new binaries. The `tail` singleton, the per-key claim
and the warm worker are gone.

## 2. Ingest: stream to S3, then load into Postgres

Two stages, and only the second touches the database:
1. **Ingest writes to S3.** The observer streams everything it captures into
   S3, buffered.
2. **Workers load S3 into Postgres.** They read new files, batch-upsert the
   rows, and refresh the rollups.

### 2.1 Stage 1: the observer writes raw files

The observer already assembles traffic into records (`records/assemble.go`):
`call_start` when a request has been sent, `call_end` with the call's rows when
it completes, `client_event` (one per analytics event), `account`,
`credential` (who a credential belongs to, `internal/identity`), `verdict` and
`ws_connection`. v9 keeps that and writes them to one stream of files per pod:

- **Path:** `<prefix>/raw/<YYYY-MM-DD>/<HH>/<pod>/<ns>-<seq>.ndjson.gz`, so
  names sort by time.
- **Buffered, as today:** a file is written when the buffer reaches 8 MiB or
  every 30 seconds, whichever comes first (the existing writer, spool and retry
  in `events/writer.go`). One PUT per pod per file instead of one per call.
- **Each completed call is its own gzip member** inside the file (gzip allows
  members back to back; any gzip reader reads the whole file). So one call's
  data is addressable as (file, byte offset, length) and the drawer fetches it
  with one ranged GET.
- **Lines:** a record is `{"record":…}`; any other line is a row as the raw
  log has it. A completed call's member holds its call records, then its rows;
  the other records (starts, events, sightings) go in members of their own.
  The path's date and hour are when the file was uploaded (the writer names it
  at each upload attempt), so a file that waited out a store outage lands
  where the lister still looks.
- **Full mode** writes the bodies; **content-free mode** doesn't. One stream
  either way.
- **The trail** (`records/trail.go`, #170): each `call_start` and `call_end`
  (and `ws_connection`) record's call carries `Trail`, the phases the
  observer saw for it, in the order they first came, and `EnvoyID`, the id
  Envoy gave the request (§2.3). Ingest writes both to `calls.trail` and
  `calls.envoy_id` (migration 0013): the start's while the call is open, the
  end's once it ends. One token per phase, times in ms since the call's first
  row, `!` for end of stream:

  | Token | Phase |
  |---|---|
  | `H@t` | request headers (`H!`: they ended the request, no body) |
  | `Bn/b@t0-t1` | request body: `n` chunks, `b` bytes, first and last chunk (`@t0` alone when they're the same) |
  | `hS@t` | response headers with status `S` (`h…!`: no body followed: a 204, a 304) |
  | `bn/b@t0-t1` | response body, as `B` |
  | `Tn@t0-t1` | WebSocket turns started on the connection |
  | `C@t`, `D@t`, `W@t` | complete, disconnect, WebSocket closed |
  | `C:e@t`, `D:e@t` | the same, for a call that didn't complete: how it ended (`client_reset`, `upstream_reset`, `timeout`; below) |
  | `+k` | `k` more tokens, past 12 |

  E.g. `H@0 B2/4120!@12-40 h200@812 b57/80211!@815-5200 C@5210`, about 55
  bytes; body chunks are one token per direction, so a call's trail stays
  under 512 bytes however many rows it has. Phases, flags, statuses, sizes and
  times only: never a body or a header value. The rows the trail sums up are
  still in the call's member; the trail is what's left when there's no member
  (an open or swept call) and what `sql` can query. MCP `trace_call` decodes it.
- **How a call ended** (#136): the row that ends an HTTP call (its
  `complete`, else its `disconnect`) has `end`, and the call's trail ends
  with it:

  | `end` | When | Trail |
  |---|---|---|
  | `complete` | The response reached its end (Envoy's own answer too, unless it was for one of the two reasons below) | `C@t` |
  | `client_reset` | The ext_proc stream ended before the response did, or before any response, and Envoy gave no reason of its own: the client went away (a cancelled call, a reply stream it reset, a long poll it closed) | `C:client_reset@t` once response headers came (the call has their status and the bytes that came), else `D:client_reset@t` (no status) |
  | `upstream_reset` | Envoy answered because the upstream reset or refused the connection (`response.code_details` `upstream_reset_…`) | `C:upstream_reset@t` |
  | `timeout` | Envoy answered because a timeout ran out (`response_timeout`, `stream_idle_timeout`, …) | `C:timeout@t` |

  Every way a call ends writes its `call_end` and its member, with the rows
  that came before the cut, so a call has no status only when no response
  headers arrived. What ext_proc can't tell: an upstream that resets in the
  middle of a body Envoy was already relaying looks like the client going
  away (`client_reset`); Envoy's access-log line for the call (`envoy_log`,
  `trace_call`: its response flags, `UR` against `DR` or `DC`) tells them
  apart. A trail written before this has no end on its `C` or `D`. The
  observer counts calls by `end` on `/stats` (`call_ends`).

**Before anything is written, the observer does only what has to happen in
the pod:**
- **Redaction:** credentials, keys and cookies are removed or hashed
  (`events/events.go:457-545`), so secrets never reach S3.
- **Facts inside bodies:** model, token counts and Claude Code's analytics
  events are pulled out of bodies (`events.ExtractDeferred`), because
  content-free mode drops the bodies. This code exists today.

**One copy in S3.** These files are the only raw data. They replace today's
`capture/`, `dt=…`, `calls/<id>` objects and the per-key Parquet files under
`v1/keys/`. They are also what a rebuild reloads.

**Goes from the observer:** the Postgres writes it never gets, per-key routing
(`records/route.go`), the keyed spool (`records/keyed.go`), keymarks, the
`keyflag` index, the per-call `calls/` objects, Parquet record files, and
`zcodec`.

### 2.2 Stage 2: workers load files into Postgres

- **Listing:** one worker at a time (`pg_try_advisory_lock`) lists `raw/` after
  a cursor every few seconds, going back 5 minutes for late uploads, and
  inserts new keys into `ingest_files(key, listed_at, loaded_at)` with
  `ON CONFLICT DO NOTHING`.
- **Loading:** any worker claims an unloaded file (`FOR UPDATE SKIP LOCKED`),
  reads it, and writes all its records in one transaction (§4), setting
  `loaded_at` in the same transaction. Each `calls` row gets its
  `(raw_key, raw_offset, raw_len)`.
- **Attempts and quarantine:** the claim counts the attempt (`attempts`) and
  sets a lease (`retry_at`, a minute) in its own transaction, before the file
  is read, so an attempt that never finishes (its worker OOM-killed) still
  counts. The load's transaction then holds the file's row, so no other worker
  takes it while it runs. A failed attempt waits 30 seconds (`retry_at`) and
  records why (`last_error`), so a bad file never holds up the others; a file
  whose 5 attempts (`ingest.MaxAttempts`) have all failed or died is
  quarantined (`quarantined_at`): no worker claims it again, `/lag` leaves it
  out, and `/metrics` counts it (`aintercept_ingest_quarantined_files`), with
  an `ALARM` log line. Only what the file itself causes counts: a file that
  can't be read, a missing one, Postgres refusing its data (SQLSTATE classes
  21, 22, 23 and 54: an index row too big), or an attempt that never finished.
  Anything else is given back, so an outage (Postgres down or its disk full, a
  failover, a timeout, the store failing, the worker stopping) never spends
  the attempts of the files the workers touch meanwhile. Retention never
  deletes a quarantined file's row (it would never be listed again). Once what
  kept a file out is fixed, an operator requeues every quarantined file
  (`ingest.RequeueSQL`):
  `UPDATE ingest_files SET attempts = 0, retry_at = NULL, quarantined_at = NULL WHERE quarantined_at IS NOT NULL AND loaded_at IS NULL`.
- **Memory per file:** a worker holds one file's records, never its rows: row
  lines (bodies, in full mode) are skipped as they stream out of gzip, a
  record line over 8 MiB (`records.MaxRawRecordBytes`) is passed over, and a
  file whose records come to more than 128 MiB (`records.RawFileBudget`,
  `WORKER_RAW_FILE_MB`: 16 times the 8 MiB an observer seals a file at) is
  refused (and quarantined after its attempts), however small it was
  compressed.
- **Safe to repeat:** every write is a keyed upsert, so a file loaded twice
  (after a crash, or a rebuild) changes nothing.
- **Rebuild:** clear `ingest_files` and the tables; the workers reload every
  file. A migration that says `-- reload:` does it for the tables it names, and
  `aintercept pg reset` for all of them (§3.4). `aintercept canon -load` loads
  one directory of files, for tests and fixtures.

### 2.3 Envoy's access log: `envoy-log/` (#170)

Each proxy pod's Envoy sends every request's access-log entry to the observer
in its pod over Envoy's gRPC access-log service
(`envoy.access_loggers.http_grpc`, to the observer's gRPC server on
localhost, the one its ext_proc filters use), beside the stdout line it still
writes. Envoy buffers the entries (16 KiB, 1 s) and drops them when the
observer is away; no request waits on them. The observer keeps the stdout
line's fields only (deny by default: `observer/envoylog.go`'s
`envoyLogLine`), the path without its query string, plus the request's Envoy
id, the listener (the connection manager's stat prefix: `ingress_https`,
`ingress_override`) and the pod, and writes them, gzipped NDJSON, through the
writer and its spool to

```
<prefix>/envoy-log/<YYYY-MM-DD>/<HH>/<MMSSmmm>-<pod>.ndjson.gz
```

every `OBSERVER_ENVOY_LOG_SECONDS` (default 60; 0: counted, not written) or as
soon as 4 MiB of lines are buffered, named by when it's written. `/stats`
counts them (`envoy_log`: lines, objects, dropped). Ingest doesn't read them;
MCP `envoy_log` and `trace_call` do.

**The Envoy id.** The first HTTP filter on every connection manager
(`set_filter_state`, the chart's `aintercept.envoyIDFilter`) stores a random
UUID (`%UNIQUE_ID%`) in the request's filter state under
`aintercept.envoy_id`. Filter state is Envoy's own, never a header, so the
upstream receives exactly what the client sent: `generate_request_id` stays
off, and a client's own `x-request-id` goes through as it came (and is logged
as the line's `x_request_id`). The ext_proc filters send the id to the
observer as a request attribute (`filter_state['aintercept.envoy_id']`), which
records it on the call's rows and records; the gRPC access log carries the
same filter state object. `e2e/envoylog_test.go` proves both through a real
Envoy on both listeners.

**Retention:** as the raw files'. The Terraform modules give `envoy-log/` its
own lifecycle rule with `raw_retention_days`, beside `raw/`'s; a bucket
managed elsewhere needs the same rule on `<prefix>/envoy-log/`.

## 3. Facts

The schema is hand-written SQL migrations (§3.4), which replaced the schema
generated from Go state types. `aintercept/internal/pg/schema.sql` is the schema
they build, to read.

### 3.1 `calls`: one row per HTTP call

**Untrusted values.** Every string in a call comes from whoever sent the
request, and Postgres refuses a btree entry over 2,704 bytes: one such value
would roll back its whole raw file. So records are capped where they're built
(`records.Clean`, in the observer) and again as a worker reads them
(`records.ReadRawFile`), the same way both times, so rows made from one value
still join:
- **Ids** (session, prompt, call, request ids) over 512 bytes become
  `sha256:<hex>` of themselves (`canon.CleanID`).
- **Other text** (a claim, a header value, a message id) is cut at 512 bytes,
  at a character's start (`canon.CapText`); the raw file keeps it whole. A
  call's path and error and a verdict's reason, which run long in real traffic
  (a page token in a query) and which no index or rollup key holds, are cut at
  4 KiB instead (`canon.CapLongText`; pg's `TestLongTextIsNeverIndexed` keeps
  them out of every index).
- **Tool names** (the request's tool list, the tools a call used, a recorded
  tool call's name) are cut at 128 bytes; a tool list keeps its first 1,000
  names and 64 KiB (`canon.CleanToolList`, `CleanToolUses`).
- **What a call did** (`detail`): each value a rollup keys by (a command, a
  file, a subagent type; a tool call's id) is capped as above; its text is kept
  as the observer cut it (`canon.CleanDetail`).

The caps leave room for the widest key a value reaches: `step_keys`' run index
(a prompt id, a session id, a call id and a command) and
`session_minute_keys`' MCP tool key (a server and a tool as JSON text, up to six
times longer escaped, beside a session id) are each about 2.1 KB at most.

| Column | Notes |
|---|---|
| `call_id` text PK | `corr`, or `corr#turn` for a WebSocket turn. A start inserts the row; the end fills it in. A start never overwrites a row that already has an end |
| `session_id` | The call's own session |
| `scope_session_id` | The session whose Requests tab lists it: its own. An analytics post is a call like any other: nothing inside it is read (§3.2) |
| `prompt_id`, `device_id`, `org_id`, `agent_id`, `key_hash`, `key_hint`, `source` | From the record |
| `account_id`, `reported_account_id`, `account_verified` | Attribution (#166, §3.3): `account_id` is the account the call is attributed to, its credential's verified owner (`credentials.account_id`) when a lookup has named one, else the account the record reports; `reported_account_id` is what the record reports, kept and never attributed when it disagrees (those calls are `reported_account_id <> account_id`); `account_verified` says which `account_id` is. Calls stored before migration 0011 keep their account as reported, verified where their credential's owner agreed |
| `kind` | The request kind (model, analytics, auth, …) derived from host and path at insert, as the Requests tab's filter uses it |
| `host`, `method`, `path`, `status`, `ip`, `transport`, `ws_turn` | From the record |
| `start_ns`, `end_ns`, `swept` | `end_ns` NULL while open; `swept` when the open-call sweep closed it (§5.5). A real end replaces a swept one |
| `model`, `effort`, `stop_reason`, token columns, `ttft_proxy_ms` | From the record |
| `tool_uses`, `detail`, `client`, `provider`, `ext` (jsonb) | As `canon.Request` has them |
| `hidden_kind`, `synthetic` | From the record |
| `request_id`, `client_request_id`, `message_id`, `parent_message_id` | For prev/next |
| `raw_key`, `raw_offset`, `raw_len` | The raw file and the byte range of this call's gzip member (§2.1) |
| `inference` | Whether it's a model call to a provider, whatever the client (`canon.IsInference`: the endpoint catalog's `model` channel, `events/endpoints.json`, but for a probe, count_tokens, a Codex prewarm or a read; handoff §11U). Written by ingest, never derived in SQL. Calls from before migration 0002 are false: attribution's trend starts at that deploy |
| `alias`, `org_check` | Override mode (docs/OVERRIDE.md): the alias host the call came through (`host` is its upstream) and the org gate's verdict (`allowed`, `denied`, `unknown`, `mismatch`, `unchecked`, `skipped`). From the record; NULL for transparent calls and calls from before migration 0005 |
| `envoy_id`, `trail` | The id Envoy gave the request (§2.3; its access-log line carries it too) and the observer's trail of the call (§2.1, "The trail"): the start's while it's open, the end's once it ends. NULL for calls from before migration 0013. `envoy_id` isn't indexed: a lookup by it bounds `start_ns` |

**Indexes:** `(scope_session_id, start_ns)`, `(session_id, start_ns)`,
`(prompt_id, start_ns)`, `(key_hash, start_ns)`, `(message_id)` and
`(parent_message_id)` where not null (the drawer's previous and next; most
calls have neither; nothing looks a call up by `request_id` or
`client_request_id`), `(kind, start_ns)` (chatter retention, §5.5), partial
`(start_ns) WHERE end_ns IS NULL`, and partial `(start_ns) WHERE NOT synthetic`.
For the session refresh (§5.2): `(session_id, coalesce(start_ns, end_ns))` (a
session's calls by their time, for its newest values) and partial
`(session_id, start_ns) WHERE prompt_id IS NULL OR hidden_kind IS NOT NULL`
(its calls with no prompt, and its hidden calls). For a step's exit codes (§5.2
`steps`): GIN on `detail -> 'results'` and on `detail -> 'calls'` (the results a
call carries back and the tool calls it made, by tool call id). For the label
(§6.1): partial `(account_id, start_ns) WHERE hidden_kind = 'title'`. For an account's devices when a lookup moves
calls off it (§3.3): partial `(account_id, device_id) WHERE hidden_kind IS NULL AND device_id IS NOT NULL`. For
`/status` (§6.4): partial `(end_ns) WHERE start_ns IS NULL` (a WebSocket turn has
only an end), `(start_ns) WHERE synthetic` (the first probe) and
`(start_ns) WHERE detail IS NOT NULL AND kind = 'model'` (whether any call kept its content; its
predicate names the kind so a step's result lookup can't take it for a scan of every call with
content, which on the cluster made a long turn's refresh never finish: that lookup is the GIN index's).

### 3.2 Analytics events: kept in the raw files, not loaded (owner decision, 2026-11-16)

Claude Code's and Codex's analytics posts (`tengu_*`, `codex_*` events) stay in
the raw files exactly as the observer writes them, but **nothing from inside
them goes into Postgres or is referenced there**. The post itself is a `calls`
row (kind `analytics`, its own session, metadata only) like any other HTTP
call. There is no `events` table.

**Why:** the client sends analytics on its own schedule, in batches that name
other sessions and prompts, so every rollup that read them had to be marked
and recomputed from events across a prompt or session as they trickled in:
the prompt refresh of a long Claude Code turn (24,504 events) went over the
worker's 60 s statement timeout and never finished, and its dirty row held
`/lag` and the worker count at their maximum. What the pages need is on the
wire, in the model calls themselves.

**What goes with them**, each now null, empty or 0 in the API (its shape
unchanged until the pages are redrawn):
- **Proxy-bypass detection:** `missed_reports`, coverage (reported, captured,
  not captured, windows) and a call's `unreported`.
- **Event rows and keys:** the Events tab, `/events/{id}`, the drawer's
  analytics, event names, hooks, heads, PRs, command words, destructive
  categories, git operations, the session's tools as events name them.
- **Friction and posture from events:** frustrated, destructive, outside-cwd,
  queries and bypassed (bypass %), sandbox, the custom CA, the turn end and
  cancels (`tengu_turn_end`, `tengu_cancel`), Codex's turn reports and
  approval policy, pastes and images, compactions and recaps, skills, hook ms.
- **Reported values:** a step's TTFT, cache-write split and cost, and every
  cost (no price table: costs are dropped).
- **Identity only events gave:** the plan, a device's platform, terminal and
  shell, and accounts and devices named only by events.
- **Turns created from `tengu_input_prompt`:** a turn is now only what its
  requests carry (Claude Code's prompt-id header, Codex's `turn_id`).

**Rebuilt from the wire instead:**
- **A step's work** from its own call's tool calls: their names and counts
  always (`tool_uses`), and with recorded content their commands, files,
  patches and the exit codes or errors their results carry back in a later
  call, matched by tool call id (§5.6).
- **A turn's text** from the new messages of its first main-class call
  (`detail.said`): the person's words, and each harness piece (system
  messages, reminders, notes) as its own typed part, named by the same list of
  markers as the Interceptor's parser (`convo.HarnessNotes`). Its size is the
  person's words' whole length.
- **Interrupted:** a step that stopped on an interrupt, or the harness's note
  in the next turn's request (Claude Code's `[Request interrupted by user…`,
  Codex's `<turn_aborted>`), which marks the turn before it.
- **Side requests:** Claude Code's title (`<session>`) and next-prompt
  suggestion (`[SUGGESTION MODE:`) requests are hidden calls (`hidden_kind`
  `title`, `suggestion`) by their notes.

### 3.3 Identity

| Table | Row | Written |
|---|---|---|
| `accounts` | one per account: email, name, org (its sightings'), codex plan, `seen_ns`; whether each of email, name and org came from a lookup (`*_verified`), and `verified_ns`, when a provider last named the account as a credential's owner (a lookup, or its account response to a call with the credential; NULL: only unverified claims name it). Index `(lower(email))` | Upsert; email, name and org: a lookup's value outranks every reported one (a JWT's claims, an account response), then the newest wins; codex plan: the newest wins; `greatest` on `verified_ns` |
| `session_accounts` | (session, account), first/last ns, from its visible calls' attributed accounts (`calls.account_id`). Index `(account_id, start_ns)` | Upsert; `least`/`greatest` on the times |
| `credentials` | one per credential (`key_hash`, never the credential), from every lookup's outcome (handoff §11U): its owner (account, org and its name, how that was learned: `lookup` or `observed`; NULL until one names it) verified at `verified_ns`, and its newest attempt's status (outcome, HTTP status, failed attempts in a row, `last_attempt_ns`, `next_attempt_ns`, type, provider, host, client, hint, whether the key is a service account's: handoff §11V); its `token_kind` (the token's type marker, such as `sk-ant-admin01`: the greatest recorded); `first_ns`. Many to one account. Index `(account_id)`. Retention deletes a row whose newest record, `greatest(verified_ns, last_attempt_ns)`, is before the cutoff | Upsert: the owner columns change only on a `person` or `org_only` record, the newest winning, so a failure never erases a known owner; the status columns take the newest record's; `least` on `first_ns` |
| `credential_lookups` | one per credential record (key_hash, ns, outcome, HTTP status): the credential's lookup log, the credential drawer's latest five (handoff §11V). Retention by its time | Insert; the same record again changes nothing |
| `session_credentials` | (session, key_hash), first/last ns: its visible calls' credentials. Index `(key_hash, last_ns)`: a credential's sessions in a window | Same |
| `account_devices` | (account, device): agent, version, first/last ns, from its visible calls' attributed accounts | Same |
| `session_edges` | (child session, parent session) | Insert if absent |
| `ingest_pods` | one per observer pod: `last_ns` (its newest record) | Upsert per file |
| `ingest_files` | one per raw file: key, listed, loaded; its attempts, lease or wait (`retry_at`), last error and when it was quarantined | §2.2 |
| `goose_db_version` | one per migration applied (goose's) | Migrations (§3.4) |
| `schema_version` | v0.6.2's schema hash, from before migrations: v0.6.2's API read it, so its pods stayed ready through the upgrade. Migration 0002 drops it | Nothing |

A person is an email group: the accounts that share an email, keyed by the
group's lowest account id. It's resolved at read from `accounts` (a handful of
rows per person). Only accounts a provider has named (`verified_ns`) link by
email or give a person their name and email: a JWT's claims are the client's
say-so, so an account only claims name is a person of its own, unnamed, and
can't take over anyone's entry or add calls to their pages (#155). A claim
never replaces a lookup's email, name or org either, so it can't move a named
account into another group.

**A call's account (#166).** The account a call reports (Claude Code's
`metadata.user_id`, Codex's `chatgpt-account-id` header) is the client's
say-so too: a client could put another person's account on its calls. So a
call is attributed to its credential's verified owner (`credentials.account_id`)
whenever a lookup has named one, and to the account it reports only when none
has (lookups off, no resolver, an org-only key, a lookup pending or failed:
`account_verified` false). `session_accounts`, `account_devices` and every
account rollup read the attributed account. A report that disagrees stays on
the call as `reported_account_id`, and the workers count those calls on
`/metrics` (`aintercept_ingest_account_mismatch_total`).

A credential's calls and lookups land in any order, so the flush does two
things:
- **It takes turns on each credential.** Before reading the stored owners, a
  flush takes a transaction-scoped advisory lock per credential it touches
  (shared for its calls, exclusive for a credential one of its lookups names
  an owner of; in one order). A flush writing a credential's calls and one
  changing its owner can't both miss each other.
- **A lookup that names another account moves the credential's stored
  calls.** When the newest owner record names a different account than the
  stored one (first confirmed, changed, or taken away by an org-only record),
  the flush attributes the credential's stored calls again, through the
  `(key_hash, start_ns)` index: one credential's calls, never all history.
  The accounts they join get their `session_accounts` and `account_devices`
  rows; the accounts they leave have those rows recomputed from the calls they
  still have (by session, and by the `(account_id, device_id)` index), a row
  whose first time predates every stored call keeping what retention deleted.
  It marks the moved calls' minutes (so their sessions' rows and accounts'
  days) and the accounts' days (every day of a session an account left).

### 3.4 Changing the schema: migrations

The schema changes by migrations: SQL files in
`aintercept/internal/pg/migrations/`, `NNNN_<name>.sql`, numbered from 0001,
forward only and embedded in the binary. Every worker runs `pg.Migrate` at
start, before it loads anything:

1. **Our part, in one transaction:** it reads the database's version (goose's
   `goose_db_version`), refuses a database newer than the build, and does what
   the pending migrations' directives ask (below).
2. **goose** ([pressly/goose](https://github.com/pressly/goose)) applies the
   pending migrations, each in its own transaction, and records each in its
   table.

Both hold the same Postgres session lock (goose's locker, id `schemaLock`), so
workers starting together migrate once. The migration's connections have no
statement timeout (a migration takes as long as it takes) and wait a minute for
a lock. The worker serves `/healthz` meanwhile, so a long migration isn't
killed by its liveness probe.

**Before migrations:** 0001 is v0.6.2's `schema.sql` byte for byte under its
`-- +goose Up` line, so a database v0.6.2 made (that file's hash in
`schema_version`) is recorded as version 1 as it stands: no reset, no reload.
Any other hash is a database the chain can't reach: with `worker.schemaReset`
(the default) the first worker resets it once, and every fact reloads; without
it the workers refuse to start. A database with tables but neither
`goose_db_version` nor `schema_version` isn't ours, and is never touched.
A database this build makes at version 1, fresh or reset, gets v0.6.2's hash
in `schema_version` too, so a rollback to v0.6.2 runs on it rather than
resetting it; the migration past version 1 drops `schema_version`, and v0.6.2's
workers then refuse the database.

**What a migration can be:**

| Kind | How | What it costs |
|---|---|---|
| In place | Plain SQL: a new table, column or index, or data rewritten in SQL | Nothing: every row stays, the pages show no gap |
| Reload | A `-- reload: <table>, <table>` line in its leading comments | Those tables and `ingest_files` are emptied before it runs, so it can change them as an empty table allows (a table it creates starts empty). The workers then list and load every raw file again: the named tables refill as the files load, and the others' upserts change nothing. Every rollup is marked dirty and recomputed as it would be from scratch |
| Reset | A `-- reset` line | The database is emptied and goose applies the whole chain; everything reloads from the raw files |

A reload or reset keeps only what the raw files still hold: rows older than the
bucket's lifecycle on `raw/` are gone. Ingest decides what to load from
`ingest_files` alone (the lister lists every raw file when it's empty), so a
reload can't load into some tables only; it reloads everything and only the
named tables start empty.

**A rollback** (an older build on a newer database) is refused: the workers
exit with "the database is at schema version N and this build's newest is M",
and nothing changes. The API is different: it reads any version from the
oldest it needs (`OLDEST` in `api/src/aintercept_api/pgstore.py`) on, so in an
upgrade the new workers can migrate while the old API pods still serve.

**Adding a migration:**
1. Add `migrations/NNNN_<name>.sql`, the next number, starting with
   `-- +goose Up` (goose's annotations otherwise as goose documents them; no
   `-- +goose Down`: migrations go forward only). Add `-- reload: …` or
   `-- reset` to its leading comments if it needs data rebuilt; prefer an in-place
   change.
2. Make the same change to `schema.sql`, a new column last in its table (as
   `ALTER TABLE` adds it). The pg tests apply the chain to an empty database and
   compare its catalog with `schema.sql`'s, and upgrade a v0.6.2 database full of
   rows through the chain, checking every row survives but in the tables the
   migrations reload.
3. Never take away what the previous release's API reads: drop or rename a
   table or column a release after the API stopped reading it. When the API
   starts reading what a migration adds, raise `OLDEST` to its number.
4. Never edit a migration once it's released: write another.

`aintercept pg reset` empties the database by hand and applies this build's
chain (the workers' DSN, `WORKER_POSTGRES_URL`). The workers, running or not,
then reload every raw file.

### 3.5 `counted_calls`: endpoints only counted

An endpoint the catalog marks `counted` (`events/endpoints.json`; for example,
Codex's global plugin directory) gets no `calls` row and no rollup marks. Its
calls are counted per **raw file**, endpoint, credential and UTC day
(`day_ns`): calls, errors, request and response bytes, first and last. A call
counts once, at its end. The row is the file's totals, set and not added, so
loading a file again writes the same row (§2.2); a credential's day is the sum
of its rows (`(key_hash, day_ns)` index). The observer never buffers these
bodies. Retention trims by `last_ns`. Not read by the API yet:
`docs/COUNTED_ENDPOINTS.md`.

## 4. Writing: one flush

1. **Collapse duplicates in Go first.** Postgres rejects an upsert that touches
   the same row twice in one statement, and a flush often has a call's start and
   end. Analytics events are skipped (§3.2). So records are merged by key before
   sending: an end wins over a start, times take the earliest and latest.
2. **One transaction, one statement per table, rows sorted by key** (sorting
   keeps concurrent flushes from deadlocking):

```
BEGIN;
  INSERT INTO calls    … ON CONFLICT (call_id) DO UPDATE …   -- the end fills in the start
  INSERT INTO accounts, credentials, session_accounts, session_credentials, account_devices,
              session_edges, ingest_pods … ON CONFLICT …
  INSERT INTO dirty (kind, key, seq) … ON CONFLICT DO UPDATE SET seq = excluded.seq
COMMIT;
```

3. **What it marks dirty** (§5.1): the minutes and credentials its calls fall
   in, and the step of each call with a prompt. A lookup that moves a
   credential's stored calls to another account (§3.3) marks their minutes and
   both accounts' days. A call carrying back tool
   calls' results also marks the steps of the calls that made them (one lookup
   per tool call id on the GIN index of `detail -> 'calls'`).

Re-running a flush changes nothing, so a retry is always safe.

**Order doesn't matter.** An end before its start, a call after a later call of
its prompt, a tool call's result before or after it: the facts are keyed upserts, and
everything that depends on order is a rollup computed after the flush commits.

## 5. Rollups

### 5.1 How refresh works

`dirty(kind, key, seq, claimed_at)` lists rollup rows that need recomputing.

A worker loops:
1. **Claim** a few dirty rows in a short transaction: set `claimed_at` on rows
   that are unclaimed (or whose claim is stale), `FOR UPDATE SKIP LOCKED`, and
   commit. No lock is held while refreshing, so flushes never wait on workers.
2. **Refresh** each claimed row in its own transaction: recompute it from the
   facts (or from lower rollups) with one `INSERT … SELECT … ON CONFLICT DO
   UPDATE`, and mark the next level dirty (minute → hour → session, and so on)
   in the same transaction.
3. **Release:** delete the dirty row if its `seq` hasn't changed since the
   claim; otherwise clear `claimed_at` so it's refreshed again.

**Coalescing:** a `step`, `prompt`, `session` or `account_day` row is claimed
only once it has been dirty for 5 seconds, so a busy one is recomputed at most
every 5 seconds however many flushes touch it. (That's one `WHERE` on the
claim.) Step 4 measures the refresh of the 1,244-step prompt and the
53,188-event session; if either costs more than 50 ms, it comes back to the
owner before anything is added.

Every refresh recomputes from the source, so it's idempotent and correct
whatever order data arrived in. **The step is the unit of a prompt's refresh:**
a step is recomputed from its one call (and its tool calls' results, one index
lookup each), its keys (`step_keys`) replace what it added to its prompt's
sums (`prompt_keys`: old taken away, new added, in the same transaction), and
the prompt's row is recomputed from those sums and a few indexed `LIMIT 1`
lookups on its steps. A new call in a 25,000-step prompt reads one call, never
the prompt's other steps; two steps of one prompt refresh one after the other
(a transaction-scoped advisory lock on the prompt). A step's number isn't
stored: the API counts it at read (`steps (prompt_id, session_id, t_ns, ord)`).
The full prompt refresh (every call at once) is only retention's, and the
from-scratch check holds the two equal. Two workers refreshing two minutes of the same
hour each mark the hour dirty, and the hour is recomputed after both commit.

### 5.2 The rollup tables

| Rollup | Grain | Computed from | Reads |
|---|---|---|---|
| `session_minutes` | (session, minute) | That minute's visible model calls (count, main and subagent, tokens, context sum, outputs known, tool calls) and hidden calls; its Requests tab rows counted by kind and credential, hidden apart (a read keeps the session's credentials, as today's tab does) | One minute's rows |
| `session_hours` | (session, hour) | Sum of that hour's `session_minutes` | 60 rows |
| `session_minute_keys` | (session, minute, kind, key) with count | Distinct things per minute: IPs, prompts (calls'), the tools its calls' tool_use blocks name, and the minute's work (kinds `w:…`, §5.6, from its steps' `step_keys`): reads and edits by file type, files by path, lines, commands by program and their failures, searches, MCP servers, subagents, commits, pushes (the Work lane's bins) | One minute's rows |
| `session_keys` | (session, hour, kind, key) with count | Sum of that hour's `session_minute_keys`. Distinct counts over a range are `count(DISTINCT key)` over these rows (minute rows at a range's partial hours) | 60 minutes' key rows |
| `steps` | call_id | One per visible model call with a prompt, from that call alone: its tokens, status, tools (`tool_uses` names and counts; with recorded content its commands, files, patches and the exit codes their results carry back, by tool call id), its work (§5.6), whether it stopped on an interrupt or its request says the turn before was, and what its new messages say. Its number is counted at read by `(t_ns, ord)` | One call, and one index lookup per tool call for its result |
| `step_keys` | (call_id, kind, key) | What a step adds to its prompt: `s:steps`, tokens, interrupts, tool counts by name, its work pieces (with a command's last run) | One step's row |
| `prompt_keys` | (prompt, session, kind, key) | Its steps' `step_keys` summed, by delta: a step refresh takes away what it added and adds what it adds now | The step's keys |
| `prompts` | (prompt_id, session) | One per prompt id on visible model calls (Claude Code's prompt-id header, Codex's `turn_id`): its time (first step), steps, tokens, tool counts, interrupted, its end (last step's), its work (its keys, each command's last exit by one `LIMIT 1` on `step_keys`), its text and typed parts (its first main-class step's new messages) | Its `prompt_keys` (its distinct tools, files and commands: tens to a few hundred rows) and four indexed `LIMIT 1` reads of its steps |
| `prompt_items` | (session, seq) | The Prompts page's list: prompts in order (with what the session's other prompts decide: its number (its place), the open tail, hidden calls), with the session's calls with no prompt interleaved | The session's prompts (hundreds) and prompt-less calls |
| `sessions` | session_id | Today's `session_rows` fields: sums from `session_hours`; distinct counts from `session_keys`; newest-wins values (effort, versions, limits, sandbox) by index lookup; `unattributed` (a visible call and no account). The turn ledger's header (§5.6): its turns, those interrupted and their times (its `prompts` rows) and its work (its `w:…` keys). A page computes the rest from these: the agent, durations, live, the label (§6.1), the children (§5.4) and Codex's limits (`agents.codex_limits` of the stored headers) | The session's hour rows and keys, its prompts rows, and an index lookup per newest value |
| `cred_minutes`, `cred_hours` | (key_hash, minute/hour, kind, hidden, agent, agent_call, provider) | Every call but a probe (handoff §11U): how many, how many are the request log's transactions, how many are model calls to a provider (`calls.inference`), the first and last. `agent_call` marks the coding agents' (Claude Code's and Codex's): the person request log and the overview read only those. `provider` is the host's (`events.ProviderOf`'s SQL twin, `refresh/sql.go providerOf`; '' for none); key_hash '' for calls with none. Indexes on the minute and the hour (the overview's window). Rows from before migration 0002 are coding agents' with no provider or model calls, until their minute next gets a call. `r_n`, `r_n_tx`, `r_inference`: the same counts of the calls chatter retention retired (`retired_cred`, §5.5); `n`, `n_tx` and `inference` are the stored calls', which the request log pages through, and a total is both | One minute's calls plus its `retired_cred` rows / 60 rows |
| `cred_days` | (key_hash, UTC day, provider) | A credential's model calls to a provider, its calls, the first and last, summed from its hours: what `/attribution` reads (§6.4). Index on the day | 24 hour rows |

Friction marks and Claude Code's skills count, read at the page from events before, are gone with them (§3.2).
Friction is the wire's now (handoff §11S): a turn's interrupt (its `prompts` row) and failed calls (an error
status, or none once ended: `failed` key rows per minute, and `steps.failed` for a turn's).

**What the wire carries (handoff §11S).** Each call names its request's tool list by hash (`calls.tools_list`);
the list itself is a `tool_lists` row, written once by ingest (a session sends a few lists) with the newest call that
carried it (`last_ns`, moved at most hourly), capped as §3.1 says. `session_minute_keys`
adds, per minute and from that minute's calls alone: `offer` and `offer_main` (the lists its visible calls and its
main thread's carried, by hash), `failed`, `compaction`, `subagent` (by agent id) and `recorded` (a call kept its
content). A range's tools offered are its distinct lists (a few key rows per hour) and those few `tool_lists` rows;
its tools used are its `call_builtin`/`call_mcp` keys. The `sessions` row adds `failed_calls`, `recorded` and
`tools` (calls by tool name) from its own key rows; `account_days` adds `tool_calls` and `failed_calls` from its
sessions' hour rows and keys in the day. Nothing reads a session's or a prompt's calls for them.
| `account_days` | (account, UTC day, agent) | The directory's numbers for that day: sessions active (their ids, and the ids of those with a model call), prompts, model calls, tokens, first and last seen, the sessions' repos (Working on, §5.6). Devices are read from `account_devices` (§6.4) | The account's sessions' hour rows and keys in that day |

A turn (handoff §11R) is a `prompts` row and a step a `steps` row; the turn ledger's values are in §5.6.

### 5.3 Dirty kinds

| Kind | Marked by |
|---|---|
| `minute` (session, minute) | a flush with a call in that minute, or whose lookup moves one to another account (§3.3); a `step` refresh of a step in it (its work keys) |
| `hour` (session, hour) | a `minute` refresh |
| `step` (call id) | a flush with that call (with a prompt); a flush with a call that carries back the result of one of its tool calls (by tool call id); the sweep closing it |
| `prompt` | retention (§5.5), for a prompt that held calls before the cut: recomputed from all its calls at once |
| `session` | an `hour`, `step` or `prompt` refresh |
| `cred_minute`, `cred_hour`, `cred_day` | a flush with a call of that credential (not a probe); a `cred_minute` refresh marks its hour, a `cred_hour` refresh its day; retention, the day its cut falls in |
| `account_day` | a `session` refresh, for each account of the session and each day it has hours (so an account seen on a session late still gets its earlier days); a flush whose lookup moves a credential's calls to another account (§3.3), for both accounts |

### 5.4 Computed at read instead

Values a late record can change but that are cheap to join by index aren't
stored: an event's `linkedTo` (the newest visible call with its request id), a
call's TTFT and cache-write values from its report, a session's children (by
`session_edges`), and the session label (§6.1).

### 5.5 Housekeeping

Run by whichever worker holds a `pg_try_advisory_lock`, so only one
runs it at a time.

- **Open-call sweep** (every 30 s): a call with no end 6 hours after its last
  data (7 days for a WebSocket), in data time as `stream/state/expire.go` does
  today, is closed: `end_ns` set and `swept` true, its rows marked dirty.
- **Retention** (hourly): delete facts older than the window in batches by
  time, and their rollup rows (a credential day once the whole day is before
  the cut; a credential once its newest record is); the prompts, sessions,
  account-days and credential days that began before the cut are marked dirty
  and recomputed from what's left. A tool list goes once the newest call that
  carried it is an hour before the cut (`tool_lists (last_ns)`: no call is
  read), and a raw file's `ingest_files` row once it was loaded before the cut
  (a quarantined one's stays for an operator). Raw files expire by an S3 lifecycle rule on
  `raw/`.
- **Chatter retention** (hourly, after retention; off unless
  `retention.chatterDays` > 0): a client's calls on the `chatterKinds`
  channels (by default analytics, session, config, catalog, metrics, flags,
  usage and infra: telemetry, session pings, settings, catalogs; not
  session_events or content, what a session does and what leaves the device)
  go after `chatterDays` rather than the window, their counts kept.
  - *Which calls:* `kind` in the list, started before the cut (`chatterDays`
    back, a whole hour), complete (started, ended, not swept: no record of it
    can still come, and a record for a deleted call would be a new row), and
    read by nothing session-scoped: no `scope_session_id` (the session
    Requests tab's rows and `session_minutes.requests`), no prompt, not a
    model call, not Codex's (its session tab lists its sessionless calls). Read
    through `calls (kind, start_ns)`, a channel at a time, so a run costs the
    calls it retires, never the history kept.
  - *One transaction per batch:* each call's credential cell (`credCells`, as
    the refresh counts it) is added to `retired_cred` (per credential and
    minute), its credential minute is marked dirty, and it's deleted. The
    refresh puts a minute's stored cells (`n`, `n_tx`, `inference`) beside its
    retired ones (`r_n`, `r_n_tx`, `r_inference`); hours sum both; a day's
    `calls` and `inference` are both together. So every total stays exact
    (the overview's requests, the person summary, /attribution, /status's first
    request), while the request log lists and pages through only what's
    stored. The from-scratch check reads `calls` and `retired_cred` the same
    way. The delete picks the calls (locked, skipping any another transaction
    holds) and returns them as they are; only what it returned is counted, so
    a call a flush updated meanwhile is counted once, as deleted.
  - *Bounded:* a run stops after `RetireBudget` (5 minutes) and goes on next
    hour, starting at the next channel (by the hour), so turning it on doesn't
    hold the lock for hours and no channel waits on another's backlog. A
    failed run is logged and retried next hour.
  - *Reloads:* every reload empties `retired_cred` (the raw files, kept at
    least the window, bring its calls back) and marks dirty every credential
    minute with retired counts, so none keeps a count its calls no longer
    give; retention trims `retired_cred` at the window's cut like the rollups.
  - *What else sees it:* SQL over `calls` (the MCP `sql` tool, the
    coverage-review skill) finds a chatter channel's calls only for the last
    `chatterDays`.
  - *Space:* Postgres reuses what the deletes free; the files don't shrink
    without `VACUUM FULL` or `pg_repack`.

`/lag` is the age of the oldest unloaded file (quarantined ones left out:
more workers can't load them) or dirty row, whichever is older. KEDA scales
`worker` on it.

### 5.6 Work (handoff §11R)

What a turn, a step, a minute and a session did, from each step's own tool calls (`refresh/prompts.go`
`stepItems`): their names and counts always (`tool_uses`), and with recorded content (`detail.calls`) their
commands, files, patches and the exit codes their results carry back (`detail.results` of a later call, by tool
call id). One rule classes a step's tool calls as pieces of work, each keyed `(kind, key, n)`:

| Kind | From | Key |
|---|---|---|
| `w:read`, `w:edit`, `w:web`, `w:mcp`, `w:spawn`, `w:tool` | each tool call by its tool's name (a shell call counts by its commands) | file type, search or fetch, MCP server, subagent type |
| `w:read_file`, `w:edit_file` | a read tool's file; each file a patch changes | its path (counted distinct) |
| `w:lines_added`, `w:lines_removed` | a patch's lines | n is the lines |
| `w:run`, `w:run_failed` | each command a shell call (or a Codex exec script) runs, with the exit code its result carries back at its place (≠ 0 failed) | program (`npm test`; '' when not recorded) |
| `w:commit`, `w:push` | a `git commit` or `git push` command | — |

- **A turn's work** (`prompts.work`): its steps' pieces summed (`prompt_keys`), each command with its last run's
  exit code (by the steps' order). Its end is its last step's.
- **A step's work** (`steps.work_pieces`, `work_kind`, `program`, `server`, `agent_id`): its pieces in order; its
  kind is its first tool call's (no tool: thinking); the API groups consecutive steps of a turn where the kind,
  program or server changes, and calls a finished turn's last group with no tool its reply.
- **A minute's and an hour's** are `session_minute_keys` and `session_keys` rows (kinds `w:…`), from the
  minute's steps' `step_keys`: the Work lane's bins and a range's work read them (`api/…/work.py from_keys`).
- **A session's** (`sessions.work`) is its `w:…` keys added up (no last exits), with its turns, interrupted turns
  and active time (its `prompts` rows: the sum of each turn's time, prompt to last step).
- **A repo's, a group's, a subagent's**: the API adds the stored works of its sessions or steps.

PRs, the head range and the last test came from analytics events and are gone (§3.2).

## 6. Pages

The API stays Python. Its routers, response models and shaping code stay. What
changes is where each page gets its data: today most pages load a whole session
or person into DuckDB and run SQL over it (`pgstore.py`, `pgstore_person.py`,
`pgstore_directory.py`). In v9 each page runs indexed reads against §3 and §5.
Ranges are snapped to whole minutes, as today (`ranges.py`).

### 6.1 Session pages

| Page | Reads | Bound |
|---|---|---|
| `/sessions/{id}` | its `sessions` row. Label: its own title, else the earliest title call from its accounts 0–5 min after its start (calls by account and time). Children by `session_edges` (named `session_parents` until step 8) | One row + a few |
| `/sessions/{id}/timeline` | lanes from `session_minutes` (bins under an hour) or `session_hours`; event names from `session_minute_keys` (bins under an hour) or `session_keys`; not-captured windows from `missed_reports`; friction from friction events (few); typed prompts from `prompts`; compactions from events by name; context points: one per main-thread call, from `calls` by `(session_id, start_ns)`; the Turns lane (one block per turn) from `prompts`; the Work lane from the `w:…` key rows | Cells and prompts of the session (hundreds). Context points are one per main-thread call, ~1,700 on the heaviest session: what the chart draws |
| `/sessions/{id}/state` | counts from `session_minutes` in the brush; distinct heads and PRs from `session_keys` in the brush (minute grain at the edges); capabilities (tools used, MCP servers and tools, skills, hooks) for the whole session from the `sessions` row; recaps by name | Cells and keys in the brush + one row |
| `/sessions/{id}/events` | a page of `events` by `(session_id, ts_ns)`, one row per event; prompt numbers by join to `prompts`; `linkedTo` by join on request id; totals from `session_minutes`' event counts | One page + cells |
| `/sessions/{id}/requests` | a page of `calls` by `(scope_session_id, start_ns)` with `kind`, hidden and captured filters, unioned with the session's `missed_reports`; for a Codex thread also its client's sessionless Codex calls in its window by `(key_hash, start_ns)`; prompt and step numbers by join to `steps`; TTFT and cache by join to the report; counts from `session_minutes` | One page + cells |
| `/sessions/{id}/prompts` | a page of `prompt_items` by `(session, seq)`, with each prompt's `steps` | One page of prompts and their steps |
| `/sessions/{id}/turns` | a page of `prompt_items`' prompts in range by `(session, seq)` with their `prompts` rows (work, end, cost) and `steps` (grouped where the kind, program or server changes; subagent steps by subagent); for a Codex thread its subagent threads (`session_edges`, their `sessions` rows), each under the parent's turn running when it started | One page of turns and their steps; a session's children |

**Text search (`q`)** on events and requests scans the session's rows in range.
That's bounded by one session's range; if it's ever too slow it gets a trigram
index, not now.

### 6.2 The drawer: `/requests/{id}`, `/details`, `/raw`, `/events/{id}`

Rendered when opened, by today's `request_detail.py`, with its inputs read from
Postgres and S3 instead of a loaded session:

- **The call:** its `calls` row.
- **The raw data:** one ranged GET of the call's member in its raw file, decoded as today (unzip,
  reassemble the stream, redact, pick out the new messages).
- **Step N of M:** the call's `steps` row and its prompt's step count.
- **Previous and next:** by `message_id`/`parent_message_id`, else by step.
- **"Delivered in step N":** the next call's step within the prompt (§8, difference 7).
- **Analytics around the call:** `events` by request id, client request id and
  tool-use id.
- **Retry and notice:** the nearby retry event and the next call, by index.
- **A `reported:` row** (a report with no captured call): its `missed_reports`
  row and the event.
- **`/events/{id}`:** the `events` row and its batch's raw object.

Bound: one call, one S3 object, a few indexed lookups. The precomputed drawer
tables and the Go drawer go.

### 6.3 Person pages

A person's scope is their accounts (from `accounts` by email group, of the
accounts a provider has named: §3.3), their
sessions (`session_accounts` by account; `unattributed`: the sessions with a
visible call and no account, through a partial index on `sessions`), and their
credentials (`session_credentials` of those sessions). Every person page reads
the scope first: the group's account rows and the person's `sessions` rows, one
per session within retention.

| Page | Reads | Bound |
|---|---|---|
| `/people/{id}` | `accounts` of the group; devices from `account_devices`; lifetime sums (missed, bypass %, agent info) and the newest values (limits, posture, live) from the person's `sessions` rows | A handful of accounts and devices; one row per session |
| `/people/{id}/sessions` | a page of the person's `sessions` rows in range, children nested (`session_parents`); labels as §6.1 | One page |
| `/people/{id}/timeline` | lanes from `session_hours`/`session_minutes` over the person's sessions in range; bands from `sessions`; typed prompts from `prompts` in range; the Work lane from the `w:…` key rows | Cells in range: up to a few thousand for a 24-hour, 5-minute view; 14 days reads hour cells |
| `/people/{id}/summary` | sums from `session_hours`; distinct counts from `session_keys`; latest values ≤ hi by index; account calls from `cred_hours`; the header row's work from the `w:…` key rows, its turns and active time from `prompts` by `(session_id, t_ns)`, its last test from the `sessions` rows | Hour cells and keys in range; one row per turn in range |
| `/people/{id}/work` | the person's `sessions` rows in range, grouped by repo (work, turns, active time are on the rows); labels as §6.1 | One row per session |
| `/people/{id}/requests` | a page of `calls` by `(key_hash, start_ns)` over the scope's credentials (a merge of a few index scans), with the scope's `missed_reports`; counts from `cred_minutes`/`cred_hours` (`agent_call` rows; the stored calls', so the pages match the rows; the summary's totals add the retired ones, §5.5) | One page + cells |

`?credential=<credentialId>` on a person's sessions, work and requests (the Attribution page's link to
`/people/unattributed`, handoff §11U) narrows the scope to one credential: its sessions by
`session_credentials (key_hash, last_ns)`, and its calls, with a session or none (`none`: the calls with no
credential). `meta.filter.credential` echoes its hint and type for the page's chip (one `credentials` row).

### 6.4 Directory, overview, status

| Page | Reads | Bound |
|---|---|---|
| `/people` | each person's row sums their accounts' `account_days` on the UTC days the window touches; the 14-day activity strip is the last 14 days' rows; live is the newest day row's last activity; sort, filter (`agent`, `q` on name, email, id, device) and page in SQL. The page's rows then read their members (`accounts`), their devices seen in the window (`account_devices`), Codex limits (the newest Codex session's, through `session_accounts`), when they missed calls their not-captured windows (`missed_reports`), and for a live person their newest session and its newest turn (Working on; otherwise the day rows' repos) | ≤ 14 rows per account: about 21,000 small rows at 1,500 people, summed in one `GROUP BY`; then one page |
| `/overview` | totals over the same rows; requests from `cred_hours` (whole hours inside the window, `cred_minutes` at its edges; `agent_call` rows); unattributed from `sessions`; an agent card's sessions are those with a model call in the window (the day rows' `call_session_ids`, and the unattributed sessions active in it); `attribution` (the share named to a person, the previous range's, the credentials without one) from `/attribution`'s counts | Same, plus `/attribution`'s counts |
| `/attribution/credentials/{id}` (handoff §11V, endpoint #20: the credential drawer) | The list's statement over one credential's rows (its `cred_days` by key in the range); its calls by UTC day from the same rows; its latest five lookups from `credential_lookups` by key | One credential's days in the range (14 rows for 14 days) and five lookups |
| `/attribution` (handoff §11U) | `cred_days` on the UTC days the range touches (`cred_hours`' hours for a range of 48 h or less), joined to `credentials`: each credential's class is read at query time (a person when an account is named, org only when only its organization is, pending before any lookup is recorded, unresolved after a failure; the calls with no credential unattributed), so a late lookup reclassifies past days with nothing to recompute. Model calls by class, provider and type in one `GROUP BY` (grouping sets: by bin, and by provider and type); the previous range's the same. The credentials without a person (the calls with no credential one row, `none`) filtered, counted by reason and paged in SQL in a fixed order (most model calls, then the latest seen: handoff §11V, no sort); the page's rows' sessions by `session_credentials (key_hash, last_ns)`, and a credential with no lookup recorded yet its hint, host and client from its newest call by `(key_hash, start_ns)`. `directories` is configuration (`AINTERCEPT_DIRECTORIES`, from the chart's `observer.identityDirectory`) | Every credential's day rows in the range: about 600 on the DigitalOcean cluster, about 21,000 at 1,500 credentials × 14 days, the agreed exception to a few hundred (owner decision, 2026-12-01). Measured (`api/tests/test_attribution.py` `test_attribution_at_scale`, 1,500 credentials active every day, a quarter without a person, on the test Postgres): a 14-day window 52 ms, a 30-day range (45,000 day rows) 73 ms, filtered 71 ms |
| `/status` | first captured call by index (its start, else its end), the first probe's while waiting, whether any call kept its content; `lastDataAt` from `ingest_pods` | Index endpoints + pods |
| MCP `pipeline_status` (docs/MCP.md) | the newest and oldest call (`calls (start_ns) WHERE NOT synthetic`'s ends); `ingest_pods`' newest load and record; the newest listed file (`ingest_files`' key) and the oldest unloaded one (the partial index of the files to load); the files to load, counted; the quarantined (partial index); `dirty`'s rows by kind, counted, and its oldest (`dirty (since)`); goose's version; the open calls by kind (`calls (start_ns) WHERE end_ns IS NULL`) | Index endpoints; each count stops at 100,000 rows (then `capped`): no read scans `calls` or `ingest_files` (`test_pipeline_status_reads_are_bounded`) |
| MCP `open_calls` | the calls that started in the window (`calls (start_ns) WHERE NOT synthetic`), grouped in one `GROUP BY`, and their totals | The window's calls: at most 24 hours a call, under `sql`'s 15 s timeout; 200 groups. A diagnostic, not a page: it reads the window's rows rather than a rollup |
| MCP `config_history` | `config_history` by `at` (indexed), and the row before the window's oldest | 201 rows + 2 |
| MCP `envoy_log` | the lines' calls: `calls` by `envoy_id` within the lines' `start_ns` range (± 1 minute, the BRIN index on `start_ns`; `envoy_id` isn't indexed) | 500 ids, a window of at most 6 hours plus 2 minutes, under `sql`'s 15 s timeout (`test_trace_reads_are_bounded`) |
| MCP `trace_call` | the call's row by `call_id` (the primary key), and a connection's turns by `call_id = ANY(<id>#1 … <id>#200)` | 1 row + 200 |

**The directory sums activity inside the window** (owner decision 2), not the
lifetime totals of the sessions active in it. A day row's numbers are its
sessions' activity that day, and it keeps their ids, so a person's sessions are
the distinct ids of the window's day rows: a session active on several days
counts once. **`/coverage` is deleted** (owner decision 3).

### 6.5 Features removed (owner decision 6)

Each of these cost a rollup table or a fold over a whole session, far more than
the rest of its page. Claude Design removed them in handoff §11Q (2026-11-15).
The UI components and API fields go in step 1b, right after step 1.

| Feature | Where | What goes | What stays |
|---|---|---|---|
| Presence | Person timeline's Presence lane; session timeline's Focus and Device lanes | `presence` on both timeline responses; `process/presence.go` | The live indicator |
| Permission, approval and network lanes | Session timeline | `permission`, `permissionChanges` and `network` on the session timeline response | The header's "Approvals bypassed" share and network count; not-captured gaps on the Model calls lane |
| Collapse ticks | Session Events tab | The `collapseTicks` parameter and `collapsedCount` | One row per event. Tool-progress tick events are classed internal at insert, so they hide behind the existing "hide client internals" toggle (handoff §11Q) |
| Capabilities "at" the brush end | Session State tab | The "up to the brush end" computation | The same values for the whole session; every "in range" count |

## 7. What goes

Measured on `8f1c6b8`. Lines are code / tests.

### Go

| Removed | Lines | Why |
|---|---|---|
| `stream/state` (the in-memory state engine) | 6,091 / 7,325 | No in-memory state |
| `stream` (the v5/v6 bucketed processor, its simulation matrix and golden fixtures); a ~150-line S3 store moves out | 3,383 / 2,946 | Leftover; only `replay` reaches it |
| `drawer` (the Go drawer, `pyjson.go`, templates) | 5,493 / 345 | The drawer renders on open, in Python |
| `render` | 2,173 / 501 | Rollups are SQL |
| `process` derivations (`promptrows`, `requestrows`, `sessionrows`, `sessionmarks`, `presence`, `personmap`, `shape.go`); `store`, `products`, `requestfacts` and the per-event part of `eventrows` stay | ~5,900 / ~1,500 | Rewritten as rollup SQL |
| `snap` | 1,014 / 238 | No snapshots |
| `rollup` (v5 layout and merge) | 1,195 / 877 | v5 |
| `worker`; replaced by a ~600-line refresher | 2,517 / 3,100 | No per-key work |
| `tail`, `keyflag` | 827 / 912 | No key queue |
| `records`: keyed spool, keymarks, per-key sink | ~650 / ~900 | No per-key routing |
| `zcodec` | 82 / 94 | No Parquet record files |
| `pg` schema generation by reflection (pool, logins and `pgtest` stay) | ~700 | Hand-written migrations |
| `cmd`: `replay`, `v1layout`, `storecheck` | 309 / 71 | Test the v5/v6 paths |

### Python

| Removed | Lines | Why |
|---|---|---|
| `V1Store` (`v1.py`), `buckets.py`, `raw.py`, `bucket_fixture.py`, `s3_fake.py` | 1,531 / ~1,760 | v5/v6 read paths |
| The v7 loader: most of `pgstore.py`, `pgstore_person.py`, `pgstore_directory.py`, `state_sql.py`, `stream_sql.py`, `person_sql.py`, `sql/*.sql` | ~2,500 / ~2,260 | Pages read Postgres directly |
| `SqlPages` and the second reader in `pages.py` | ~580 | One reader |
| `rollups.py`, `directory.py`'s Python fold, `claude_code.py`'s `load_session` | ~600 | Rollups are SQL |
| The test oracle, `side_by_side.py`, `test_v8_*`, `test_oracle.py` | ~2,900 | One parity test (§8) |
| DuckDB and ADBC, the API's 4 Gi scratch volume and DuckDB memory settings | — | No DuckDB |

### Tables: 43 → 22

**Facts (9):** `calls` (replaces `requests`, `request_txs`, `request_reports`,
`request_missed`, `session_last`, `prompt_index`, `codex_turns`,
`session_request_rows` and `prompt_steps`), `events` (replaces `event_rows`),
`accounts`, `session_accounts`, `session_credentials`, `account_devices`,
`session_edges`, `ingest_pods`, `schema_version`.

**Rollups (12) and the dirty list:** `session_minutes`, `session_hours`, `session_minute_keys`, `session_keys`,
`missed_reports`, `prompts`, `steps`, `prompt_items`, `sessions`,
`cred_minutes`, `cred_hours`, `cred_days`,
`account_days`, plus `dirty`.

**Removed:** `keys`, `dirty_keys`, `workers`, `tail`, `dirty_inputs`,
`batch_parts`, `session_marks`, `presence_segments`, `session_tools`,
`call_tool_uses`, `session_call_days`, `agent_calls`, `agent_call_hours`, the
`dim_*` tables, `session_call_accounts`, `session_title_calls`, and the four
`drawer_*` tables.

### Docs, chart, CI

- `docs/STREAMING_PIPELINE.md` (1,683 lines) is deleted; this file replaces v8's
  2,722 lines.
- Chart values that go: `rollup.warmBytes`, `rollup.parallel`,
  `observer.keyBuffers.*`, `api.memoryLimit`, `api.threads`,
  `api.stateless.cache*`, `api.store`, and Postgres's
  `max_locks_per_transaction=256`.
- CI: the simulation matrix jobs, the no-race second pass, the oracle job and
  the v7/v8 side-by-side suites go with their code.

| | Now | After (estimate) |
|---|---|---|
| PR checks (wall) | 10–12 min | ~5 min |
| Nightly (wall) | ~35 min | ~5 min |

## 8. Not breaking what's shipped

**The bar:** the same data on every page. API responses are compared as parsed
JSON values, so formatting never counts and only data differences fail.

**The baseline:** before anything changes, record every response of the 4,248
parity URLs from today's main on the real capture, kept privately outside the
repo.

| Group | URLs |
|---|---|
| Drawer (detail, raw, details for ~600 calls) | 1,804 |
| Session pages | 1,440 |
| Person pages | 748 |
| Single events | 244 |
| Status, overview, directory | 12 |

**Approved differences, and nothing else:**
1. **Minute snapping** (#63).
2. **The label rule** everywhere: a session's own title, else the earliest
   title call from its accounts within 5 minutes (v8 decision 2).
3. **A resent analytics batch counts once** (decision 4).
4. **The directory and overview sum activity inside the window** (decision 2).
   Their URLs are checked against a from-scratch SQL computation of the new
   numbers.
5. **`/coverage` is gone** (decision 3); its URLs leave the set.
6. **Four features are removed** (decision 6, §6.5). Their response fields are
   left out of the comparison.
7. **"Delivered in step N"** in the drawer is numbered within the prompt, like
   "Step N of M". Today it counts every model call since the session began
   (`request_detail.py:612,643,1148,1169`), which would mean counting a whole
   session's calls each time a drawer opens.

**In CI:** the API tests and generated samples run against Postgres loaded by
`canon -load` from the repo's synthetic datasets (today they run against the v5
store). One parity test compares every URL of the CI datasets as data. The real
capture's 4,248 URLs run locally before each merge, never in CI.

## 9. Build order: one step at a time

Each step is one PR by one agent, reviewed and merged before the next starts.
Every step has its tests written first, `make check` green, its pages equal to
the baseline as data, and its write or refresh cost measured flat at 1,000 vs
50,000 events in a session.

**Main stays deployable throughout:** ingest writes the new tables alongside
the old path from step 3; each page switches to v9 behind the existing reader
seam (`pages.py`) in its own step; the old path is deleted only in step 8.

| Step | What | Done when |
|---|---|---|
| 1 | **Baseline and parity test.** Record the 4,248 responses from today's main. A test that compares parsed JSON | The baseline compares equal to a fresh run of today's main |
| 1b | **Remove the four features** (§6.5) per handoff §11Q: import the handoff, delete the UI components and the API fields, class tick events internal, rerun UI parity | UI parity green against §11Q's 572 specimens; the baseline comparison passes with the removed fields skipped |
| 2 | **Facts and the loader.** Migrations for §3, the flush (§4) as a Go package, `canon -load` | The real capture loads; reloading it, or loading it in shuffled order, gives the same rows; flush cost flat; database bytes per person-day reported |
| 3 | **Ingest streams raw files to S3; workers load them** (§2), alongside the old path until step 8 | `make up && make verify`: a request through the proxy appears in `calls` and `events`; the observer has no Postgres connection; S3 PUTs per pod are one per 8 MiB or 30 s |
| 4 | **Rollups** (§5) | Every rollup equals a from-scratch computation over the facts, after loading the capture in shuffled order; refresh cost flat |
| 5 | **The drawer** reads v9 (§6.2); its tests and samples move to the Postgres fixture | 1,804 drawer URLs equal |
| 6 | **Session pages** read v9 (§6.1), with their tests and samples | 1,440 + 244 URLs equal |
| 7 | **Person pages, directory, overview, status** read v9 (§6.3, §6.4), with their tests and samples | 748 + 12 URLs equal, or equal to the new computation for the directory |
| 8 | **Delete** everything in §7: the old ingest path, worker, loader, DuckDB, chart values, CI jobs | `make check` green; line counts and CI times reported |
| 9 | **Deploy** to the DigitalOcean cluster with an empty Postgres, `helm upgrade` (never uninstall) | Pages load on new traffic; `/lag` under 30 s |
| 10 | **Remove the parity check.** Once the deploy is confirmed: delete `scripts/parity_compare.py` and its test, and the private baseline recordings. The ordinary API tests on the synthetic datasets stay | `make check` green |

**Estimate.** The real work is steps 4, 6 and 7: re-expressing about 6,400
lines of today's derivations (`requestrows`, `promptrows`, `sessionrows`,
`eventrows`, `presence`, `sessionmarks`, `personmap`) as rollup SQL with the
same data. The reviewer's estimate is 70–110 hours of agent work in total.
Part of the logic already exists as SQL in the API (`sql/*.sql`,
`state_sql.py`, `stream_sql.py`), which should help, but the estimate is
re-checked against real progress after step 4.

## 10. Owner decisions (2026-11-14)

1. **Ingest writes only to S3; workers load S3 into Postgres** (§2). The
   observer streams raw files, buffered by size and time, and never touches
   the database. (This replaces the earlier decision that the observer insert
   into Postgres directly.)
2. **The directory sums activity inside the window,** from a per-(account,
   day) rollup.
3. **`/coverage` is deleted.**
4. **Analytics events are upserted on their own unique id,** so a resent batch
   counts once.
5. **One raw copy in S3:** the ingest files. Each call is a gzip member
   inside its file, so Postgres points to it by file, offset and length.
6. **Four features are removed from the UI** (§6.5): presence, the permission,
   approval and network lanes, collapse ticks, and capabilities "at" the brush
   end. Claude Design updates the designs.
