# Counted endpoints

Some endpoints are busy and carry nothing about the person. AIntercept sees
their calls but doesn't store them: no body is buffered or parsed, no schema
sample is taken, and no `calls` row is written. What's kept is a count per
endpoint, credential and day.

**Not in the UI yet.** The counts are in Postgres (`counted_calls`, below), but
no API endpoint or page reads them. These calls don't appear in a person's
request log at all. Tracked in
[#131](https://github.com/Blink-Build-Studios/AIntercept/issues/131).

## Which endpoints

Entries in the endpoint catalog (`aintercept/internal/events/endpoints.json`)
with `"status": "counted"`. Each has a `reason`:

| Entry | Endpoint | Why it's counted |
|---|---|---|
| `chatgpt.plugin_directory` | `GET chatgpt.com/backend-api/ps/plugins/list` | OpenAI's global plugin directory (`scope=GLOBAL`): about 100 pages of 1–3 MB, the same for everyone, which Codex downloads several times at each start (about 500 calls and 0.5 GB per start). The person's own plugins are `/backend-api/ps/plugins/installed`, which stays a normal endpoint. |

To count another endpoint, add an entry, or change one's status to `counted`,
with a `reason`. Then add a case to `TestCounted`
(`aintercept/internal/events/catalog_test.go`). Count only an endpoint whose
calls carry nothing about the person; anything that might belongs in
`backlog`.

## What happens to a counted call

| Stage | What it does |
|---|---|
| Envoy | Passes the call through untouched. |
| Observer | Keeps the request and response sizes and the status; never buffers the bodies (no memory held, no parse), takes no schema sample. The call's header and complete records go to the raw files as usual, with no bodies. |
| Worker | Writes no `calls` row and marks no rollup. Each call's end adds to its raw file's row in `counted_calls`. |
| API, UI | Nothing yet (#131). |

## `counted_calls`

| Column | |
|---|---|
| `day_ns` | The UTC day, as its start in ns (as `cred_days`) |
| `endpoint` | The catalog entry's `id` |
| `key_hash` | The credential (salted hash), as on `calls` |
| `raw_key` | The raw file the calls ended in |
| `calls`, `errors` | Calls, and those with status 0 or ≥ 400 or an error |
| `request_bytes`, `response_bytes` | Totals |
| `first_ns`, `last_ns` | The first and last call's end |

**One row per raw file.** A row holds one raw file's totals, and loading the
file again sets the same values (`docs/PIPELINE.md` §2.2: every write is a
keyed upsert). A credential's day is the sum of its rows:

```sql
SELECT endpoint, sum(calls) AS calls, sum(errors) AS errors, sum(response_bytes) AS bytes
FROM counted_calls
WHERE key_hash = $1 AND day_ns = $2
GROUP BY endpoint;
```

Retention deletes a row once its newest call is older than `retentionDays`,
like the other facts. A probe's calls (`synthetic`) aren't counted.
