# Schema sample reporting (`schemareport`)

The observer captures a **structure-only fingerprint** of every transaction it
did *not* fully recognize (no model **or** no token usage extracted) and writes
it to the object store under a `schema-samples/` prefix. `schemareport` reads
those samples and prints a **redacted report** of the distinct endpoint/body
shapes we don't yet handle — so coverage can be extended **without anyone handing
over sensitive data or environment access**.

## Why it exists

The intended hand-off: someone runs the stack in *their own* account and, when
asked "what's flowing through that we don't understand yet?", runs one command
and sends back the JSON. The report contains structure only:

- **JSON bodies** → a skeleton where every object **key is kept** but every scalar
  **value is replaced by its type** (`str(<=64)`, `int`, `bool`, …). No value is
  ever present.
- **Protobuf, SSE, WebSocket and cut JSON bodies** → their structure too (see
  "Body kinds" below): field numbers and wire types, a skeleton per event or
  message type, a cut body's prefix.
- **Other bodies** → a classification (`text`/`binary`/`empty`) + length. A
  compressed body is decoded first (gzip, br, zstd); one in another encoding
  is `binary`.
- **Headers** → names only, except a small allowlist of non-secret SDK/version
  markers whose values are kept. The sensitive set (authorization, cookies, …) is
  never present.
- Plus routing metadata (host/method/path/status) and the pseudonymous `key_hash`.

With `--redact-keys`, object **keys** are scrubbed to length buckets too, for a
report that carries nothing identifying at all — structure only.

## Usage

`schemareport` reuses the **same `OBSERVER_S3_*` environment** the observer uses,
so point it at the same bucket/credentials:

```sh
export OBSERVER_S3_BUCKET=your-telemetry-bucket
export OBSERVER_S3_REGION=nyc3
export OBSERVER_S3_ENDPOINT=https://nyc3.digitaloceanspaces.com   # DO Spaces / MinIO; omit on AWS
export OBSERVER_S3_ACCESS_KEY_ID=...                              # omit on AWS (uses IRSA)
export OBSERVER_S3_SECRET_ACCESS_KEY=...
# export OBSERVER_S3_PREFIX=aintercept                             # if the sink used a prefix

# From the repo root:
make schema-report                      # full report as JSON to stdout
make schema-report ARGS="--format text" # human summary
make schema-report ARGS="--redact-keys" # also scrub object keys

# Or directly:
cd aintercept && go run ./cmd/schemareport --format json --out report.json
```

### Incremental runs (don't resend the same data)

Every run prints a watermark on stderr:

```
schemareport: scanned 12 objects, 48 samples, 3 distinct endpoint shapes. Next run: --since 1730000000000000000
```

Pass that integer back as `--since` next time to get **only new shapes** since the
last run:

```sh
make schema-report ARGS="--since 1730000000000000000"
```

`--since` also accepts an RFC3339 timestamp (`--since 2026-10-24T00:00:00Z`). The
watermark is last-modified/timestamp based and is also used to skip old objects
before downloading them, so repeat runs are cheap.

## Report shape

```jsonc
{
  "generated_at": "2026-10-24T...Z",
  "watermark_ns": 1730000000000000000,   // pass as --since next run
  "samples_scanned": 48,
  "objects_scanned": 12,
  "keys_redacted": false,
  "endpoints": [
    {
      "host": "api.newprovider.example",
      "method": "POST",
      "path": "/v2/infer",
      "reason": "no_model,no_usage",       // which extractor(s) missed
      "count": 30,
      "statuses": { "200": 28, "429": 2 },
      "models": [],                          // distinct models seen, when any
      "safe_headers": { "user-agent": "newprovider-sdk/1.2.3" },
      "request_header_names": ["authorization", "content-type", ...],
      "request_shapes": [
        { "kind": "json", "count": 30,
          "skeleton": { "model": "str(<=64)", "input": { "prompt": "str(>4k)" } } }
      ],
      "response_shapes": [ ... ]
    }
  ]
}
```

A stream's variant carries `events` or `messages` (by type) in place of
`skeleton`, and a framed body its `framing`.

Endpoints are ordered busiest-first, so the shapes worth adding capture for are at
the top. To extend coverage, map the skeleton's keys to the extractor in
`aintercept/internal/events/` (model via `usage.go`/`ModelFromPath`, usage via
`applyUsageJSON`, tools via `tools.go`).

## Body kinds

Each half of a sample (`request`, `response`) is a `BodyShape`: its `kind`,
`byte_len`, `content_encoding`, and its structure. Every kind keeps the same
contract: keys, field numbers, type names and length buckets (`0`, `<=8`,
`<=64`, `<=512`, `<=4k`, `>4k`), never a value. One sample's structure is
capped at 2,000 nodes and depth 40; `truncated: true` says a cap was hit or
the body was cut.

| `kind` | When | Structure |
|---|---|---|
| `json` | A JSON body, or one cut at the observer's buffer (512 KiB for a response, 4 MiB for a request; `truncated: true`, the prefix's skeleton, read by a tolerant parser that stops at the cut). A gRPC or Connect body in JSON (`+json`) too, with `framing` and `messages`. | `skeleton`: keys verbatim, scalars `str(<bucket>)`, `int`, `float`, `bool`, `null`; an array `{"array[n]": [its distinct element shapes]}`. |
| `protobuf` | `application/proto`, `application/x-protobuf` (Connect unary, plain): one message. `application/grpc`, `application/grpc+proto`: gRPC's 5-byte prefix, `grpc-encoding` gzip. `application/connect+proto`: Connect streaming's envelope. A reply labelled otherwise to a Connect or gRPC request (claude.ai's timeline says `text/event-stream`) is read as its request's framing. | A field tree, without a schema: `{"1": "string(<=64)", "2": {"1": "varint", "3": {"repeated": [{"1": "string(<=8)"}]}}, "4": "bytes(>4k)"}`. Wire types `varint`, `fixed32`, `fixed64`; a length-delimited value is `string(<bucket>)` when it's printable UTF-8 (checked, never kept), else a nested message when it parses whole as one, else `bytes(<bucket>)`; `empty` is zero-length. A bare message is in `skeleton`; a framed body (`framing`: `grpc` or `connect`) in `messages`: `message`, and Connect's end-of-stream JSON as `end`. |
| `sse` | An event stream. | `events`: per event type (its `event:` line, else its data's `type`, else `message`), the distinct skeletons of its data. |
| `ws` | A WebSocket connection on an endpoint the catalog doesn't name, or names as backlog: one sample per connection, at its close (reason `websocket`). The request half is the client's messages, the response half the server's. | `messages`: per message type (a JSON message's `type`, else `text` or `binary`), the first message's skeleton (JSON's, or a binary message's protobuf tree), cut at 16 KiB. |
| `text`, `binary`, `empty` | Anything else. | None: the length only. |

A stream keeps at most 32 types and 8 distinct structures (variants) per
type, and its variants' nodes count against the one cap. Two structures are
the same variant when their leaf paths and base types match (a 3-byte and a
3,000-byte string are both `str`). An event or message type is kept only when
it reads as a protocol's name (letters, digits and `._-:/`, at most 64
characters and three digits); anything else is `other`.

The structure is built on the observer's drain goroutine, from the bodies it
buffered anyway, and only for a transaction it's about to sample: linear in
those bytes, capped by the node and depth caps, fail-open. A WebSocket
connection chosen for a sample holds its first message of each type (at most
32 of 16 KiB, charged to the memory budget) until it closes.

## The endpoint catalog and the report's lists

`aintercept/internal/events/endpoints.json` names every endpoint we know: its
host(s), method(s) and path pattern (`*` is one segment, a final `**` the
rest; the first matching entry wins), its **channel** (what it carries: model
calls, a remote session's events, metrics, config, …) and its **status**:

| Status | Meaning | Sampled |
|---|---|---|
| `parsed` | An extractor reads it. | When the extractor missed something (`no_model`, `no_usage`, `no_tools`, `no_conversation`; `no_account` for an account endpoint that didn't name the person). |
| `backlog` | Known and worth parsing, not parsed yet. `note` says what it carries. | Once per new shape per replica. |
| `ignored` | Reviewed and judged to carry nothing. `reason` says why; `shapes` lists the shapes reviewed. | Only at a shape not in `shapes`. |
| `counted` | Seen, never read or stored: no body buffered or parsed, no `calls` row, only a count per credential per day (`docs/COUNTED_ENDPOINTS.md`). `reason` says why. | Never. |

A **shape** is a hash of a sample's body kinds (and framing) and leaf key
paths (`a.b[].c`; a protobuf field's numbers; a stream's types, as
`events[message_start].message.id`), never its values (`events.ShapeOf`). A
new event or message type is a new shape. Nothing the catalog doesn't name is
presumed known: it is sampled as before.

The catalog is also each request's channel: the pipeline stores it as
`calls.kind` (`events.RequestChannel`; `unknown` when the catalog doesn't name
the endpoint), and the API reads the same file (`make regen` copies it to
`api/src/aintercept_api/endpoints.json`).

`schemareport` places every sample with the **current** catalog, so a sample
taken before an entry existed lands on the right list. The report has four:

1. **unrecognized**: not in the catalog, or a parsed endpoint with a gap.
   Triage: add an entry (parsed, backlog or ignored), or fix the extractor.
2. **ignored_shape_changed**: an ignored endpoint at a shape nobody reviewed.
   Review it; then add the shape to the entry, or move it to backlog.
3. **backlog**: known endpoints not parsed yet, busiest first, with their notes.
   This is the parsing work, in order of traffic.
4. **client_event**: client events the registry lacks (next section).

Each endpoint lists its catalog entry and the shapes seen, so marking one
reviewed is a copy from the report. `by_status` counts each list; `ignored`
counts the samples at a reviewed shape, which aren't listed.

To add an entry: read its samples, choose its channel and status, write the
note (backlog) or reason and shapes (ignored), and add a case to
`TestRequestChannel`. Mark an endpoint `ignored` only when no shape of it can
carry content; anything that might is `backlog`.

### What else is not sampled

Two cases on model calls are not gaps:

- **A refusal in the provider's error shape.** A request recognized as a model
  call (its model was read) that got status ≥ 400 with a JSON `{"error": …}`
  body has no usage or tools by nature, and the error shapes have their own
  corpus (`TestErrorShapesMatchCorpus`). An empty or non-JSON error body, or an
  error from a request that wasn't recognized as a model call, is still sampled.
- **A tool-less call.** `no_tools` means the conversation carries
  `tool_use`/`tool_result` blocks but no tool catalog was read, i.e. tools are
  declared somewhere new. A call with no tools at all is not a gap.

## Client analytics events (new events and fields)

Clients like Claude Code report their own analytics (`client_event` rows).
Those events change often, so the observer checks each one against a registry
of known event names and field paths
(`aintercept/internal/events/client_events/<client>.json`, one per client):

- An unregistered event name, or a known event carrying new fields, is still
  recorded in full, and its row is marked `client_event.new_event` /
  `client_event.new_fields` (filterable in a dashboard).
- A structure-only sample (field names and types, no values) goes to
  `schema-samples/` once per new shape per replica, with reason
  `new_client_event` or `new_client_event_fields` and path
  `/api/event_logging/v2/batch#<event_name>`, so `make schema-report` lists
  each new event alongside unrecognized request shapes. `new_fields` names the
  added paths.

To fold what's been seen into the registry:

```sh
make client-event-registry   # pulls client_event rows, ADDS new names/paths (never removes)
python3 -I scripts/client_event_registry.py aintercept/internal/events/client_events DIR   # the same, from a directory of schema samples alone
git diff aintercept/internal/events/client_events/   # review
# rebuild + deploy the observer; those shapes stop being reported as new
```

Then decide whether any new event or field deserves first-class extraction
(a top-level column or dashboard panel).

