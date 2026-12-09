# Checks

What step 1 runs. Each check has a goal, how to run it, and what's signal and
what's noise. The retrospective (step 4) can add, change or drop checks here.
Note each change under "Changes" with the run that prompted it.

Conventions:
- **Window:** the last 24 hours (`$NOW - 86400e9` to `$NOW`, Unix ns) against
  the 7 days before. Get `$NOW` from `SELECT (extract(epoch from now())*1e9)::bigint`.
  With chatter retention on (`retention.chatterDays`, docs/PIPELINE.md §5.5),
  `calls` holds a chatter channel's rows only for the last `chatterDays`: when
  a baseline needs older rows of those channels, shorten it to that and say so,
  so what only chatter carried (a client version, an error share) isn't
  reported as new.
- **Paths:** compare normalized paths: ids replaced (`regexp_replace(split_part(path, '?', 1), '[0-9a-f-]{20,}|[A-Za-z0-9_-]{24,}', '{id}', 'g')`).
- **Limits:** `sql` returns 500 rows, so aggregate in SQL; don't page raw rows.
- **Content:** look at structure, never values. `raw_read` only when a shape
  can't be understood from samples, and nothing from it goes into an issue.

## C1. Endpoints the catalog doesn't name

**Goal:** new endpoints, or renamed ones.

```sql
WITH recent AS (
  SELECT host, method, <normalized path> AS p, count(*) n, count(DISTINCT key_hash) creds,
         min(start_ns) first_ns
  FROM calls WHERE kind = 'unknown' AND start_ns >= $NOW - 86400e9 GROUP BY 1, 2, 3),
before AS (
  SELECT DISTINCT host, method, <normalized path> AS p FROM calls
  WHERE kind = 'unknown' AND start_ns >= $NOW - 8*86400e9 AND start_ns < $NOW - 86400e9)
SELECT r.*, b.p IS NULL AS new FROM recent r LEFT JOIN before b USING (host, method, p)
ORDER BY new DESC, n DESC;
```

Then `schema_samples` for the window, filtered by host or path, to see each
one's shape (`status: unrecognized`, no `catalog_id`).

- **Signal:** a new path on a known host; a known path on a new host; a client
  moving to a new version of an endpoint (`/v1/x` → `/v2/x`).
- **Noise:** the probe (`synthetic`); one-off 404s from a client's typo (one
  credential, one call).

## C2. New shapes of known endpoints

**Goal:** a known endpoint whose fields changed.

`schema_samples` for the window, then:
- `status: backlog` with a `shape` not seen in the 7 days before: new fields on
  a channel we don't parse yet;
- `status: ignored_shape_changed`: an ignored endpoint now looks different;
  review whether it still carries nothing;
- `status: unrecognized` with a `catalog_id` (a **parsed** endpoint with a gap):
  `reason` names what the extractor missed (`no_model`, `no_usage`, `no_tools`,
  `no_conversation`, `no_account`).

Compare key paths between the old and new shapes; report the added and removed
ones.

- **Signal:** a parsed endpoint with a gap (a regression or a new format: the
  highest priority); new fields on `session_events`, `content`, `browser` or
  `model` channels.
- **Noise:** shapes that differ only in map-style keys (a repository or file
  name used as a key, such as `current_branches.<repo>`). Report the pattern
  once, not each shape.

## C3. Analytics events and fields

**Goal:** what the registries don't know yet.

`schema_samples` with `reason: new_client_event` (unknown event names) and
`new_client_event_fields` (`new_fields` on known events). Group by source
(Claude Code, claude.ai, Codex, ChatGPT web, OTel) and event name.

- **Signal:** a new event family (a new prefix); new fields that name a model,
  a tool, a file, a cost or an identity.
- **Noise:** none to filter. Every event goes to the registry merge. Only ask
  about the ones worth a first-class field.

## C4. Credentials no resolver takes

**Goal:** calls that can't be attributed to a person.

```sql
SELECT credential_type, token_kind, provider, host, client, outcome, count(*) creds, max(last_attempt_ns) last
FROM credentials WHERE (outcome IN ('no_lookup', 'invalid', 'refused', 'challenged') OR credential_type = 'other')
  AND coalesce(last_attempt_ns, first_ns) >= $NOW - 86400e9
GROUP BY 1, 2, 3, 4, 5, 6 ORDER BY creds DESC;
```

And their volume:

```sql
SELECT cr.credential_type, cr.token_kind, c.host, c.kind, count(*) calls
FROM calls c JOIN credentials cr USING (key_hash)
WHERE c.start_ns >= $NOW - 86400e9 AND cr.account_id IS NULL GROUP BY 1, 2, 3, 4 ORDER BY calls DESC;
```

- **Signal:** a new `token_kind` (a key's type marker such as `sk-ant-xyz01`,
  most often under `credential_type` `other`) with model calls; `refused` or `invalid` growing for a type that resolved before (a
  provider changed its account endpoint).
- **Noise:** `unreachable` spikes (provider outages); a single credential.

## C5. Clients, versions, models

**Goal:** who is calling with what.

```sql
SELECT source, client_mode, client_version, count(*) calls, count(DISTINCT key_hash) creds, min(start_ns) first_ns
FROM calls WHERE start_ns >= $NOW - 86400e9 GROUP BY 1, 2, 3 ORDER BY first_ns DESC LIMIT 100;
```

The same for `model`, for `inference` calls. Flag what has no rows in the 7
days before.

- **Signal:** a new client (`source` empty on model calls: a harness AIntercept
  doesn't tag); a new model family; a client version that coincides with a C2
  or C6 finding.
- **Noise:** patch versions on their own.

## C6. Errors and protocols

**Goal:** breakage and protocol moves.

```sql
SELECT host, kind, status / 100 AS class, error, transport, count(*)
FROM calls WHERE start_ns >= $NOW - 86400e9 AND (status >= 400 OR status IS NULL OR error IS NOT NULL)
GROUP BY 1, 2, 3, 4, 5 ORDER BY 6 DESC LIMIT 100;
```

Compare each group's share of its host's calls with the 7 days before. Also the
`transport` mix per host and kind (HTTP, SSE, WebSocket): a client moving a
channel to a new transport.

- **Signal:** a status class that grew (more than double, at least 20 calls);
  errors with an empty or non-JSON body on model calls; a new transport for a
  `model` or `session_events` channel.
- **Noise:** 429s at a plan's limit; 401s from one expired credential.

## C7. Counted endpoints

**Goal:** whether counting still saves what it should. Only if this build has
`counted_calls` (`schema` lists it).

```sql
SELECT endpoint, sum(calls) calls, sum(response_bytes) bytes, count(DISTINCT key_hash) creds
FROM counted_calls WHERE day_ns >= $NOW - 86400e9 - ($NOW % 86400e9) GROUP BY 1 ORDER BY calls DESC;
```

- **Signal:** a counted endpoint whose volume changed tenfold (the client
  changed its behaviour; reread the catalog's reason).
- **Noise:** day-to-day variation.

## C8. What the tools couldn't show

**Goal:** data gaps (SKILL.md, step 1). These aren't queries; they're a
question to ask at the end of every check: what would have answered this better,
and does the codebase already have it?

Known places to look first:

| Question | Where the data is | Over MCP today |
|---|---|---|
| Why didn't a credential's lookup resolve, per resolver? | The observer's `/stats` (`identity.by_resolver`, `no_resolver`, `other_kinds`), per pod | `credentials.outcome` per credential only |
| Is the pipeline behind? | `ingest_files` (`loaded_at` null; `quarantined_at` set: given up on, `last_error` says why), `ingest_pods.last_ns` | Yes, with `sql` |
| What did the sampler drop (cap, repeats)? | The observer's processor stats (`SchemaCapHit`, `SchemaShapeRepeat`) | No |
| What does Envoy see that never reaches a row (TLS failures, resets, upstream 5xx)? | Envoy's admin counters | No |
| What's in a response over the observer's buffer (512 KiB)? | Nowhere: the sample and the raw record are cut | No (not kept) |

Then scan the source (SKILL.md, "Look for gaps in the source"). A starting
point; confirm each in the code, since files move:

```sh
# What MCP exposes today
grep -n "@server.tool" -A2 api/src/aintercept_api/mcp_server.py
# What a call carries, against what calls stores
grep -n "parquet:" aintercept/internal/canon/canon.go | head -80
grep -n "CREATE TABLE calls" -A80 aintercept/internal/pg/schema.sql
# What the observer counts
grep -rn "json:\"" aintercept/internal/identity/stats.go aintercept/internal/events/processor.go
# Record kinds in the raw files, against what the flush loads
grep -n "Kind[A-Z][A-Za-z]* *=" aintercept/internal/records/*.go
grep -n "case r.Kind ==" aintercept/internal/flush/flush.go
```

Report a gap only when it mattered to this run's findings, or a check keeps
working around it, not every time.

## C9. Override aliases' org checks

**Goal:** who uses the override aliases (docs/OVERRIDE.md), and the calls the
org gate couldn't check. Only if this build has `calls.alias` (`schema` lists
it) and the deployment has override on.

```sql
SELECT alias, host, org_check, count(*) calls, count(DISTINCT key_hash) creds
FROM calls WHERE start_ns >= $NOW - 86400e9 AND alias IS NOT NULL
GROUP BY 1, 2, 3 ORDER BY calls DESC;
```

The `unknown` calls by credential type (an unknown credential is how a foreign
one whose org is never learned shows up):

```sql
SELECT coalesce(cr.credential_type, 'none') credential_type, c.alias, count(*) calls, count(DISTINCT c.key_hash) creds
FROM calls c LEFT JOIN credentials cr USING (key_hash)
WHERE c.start_ns >= $NOW - 86400e9 AND c.org_check = 'unknown'
GROUP BY 1, 2 ORDER BY calls DESC;
```

- **Signal:** `unknown` volume growing, or a credential type that stays
  `unknown` across days (no lookup and no org header: never checked);
  `mismatch` at all; `skipped` (the gate didn't answer: the observer was slow
  or down); `denied` from a credential type that was allowed before.
- **Noise:** a credential's first call on each pod (`unknown` once per pod);
  Gemini and catch-all aliases, which are always `unknown`.

## Changes

(The retrospective adds lines here: date, the check, what changed, why.)
