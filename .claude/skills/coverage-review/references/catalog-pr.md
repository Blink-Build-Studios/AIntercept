# The catalog PR

One PR per run, holding everything decided in the interview that isn't a "Build
it". Open it only if there's something in it.

**Branch:** `coverage-review/<YYYY-MM-DD>`, from an up-to-date `main`. If the
repository is a fork, push to the fork and open the PR against upstream.

## What goes in

### 1. Catalog entries: `aintercept/internal/events/endpoints.json`

One entry per **Count it**, **Ignore it** or **Leave it**:

```json
{"id": "<provider>.<name>", "hosts": ["<host>"], "methods": ["<METHOD>"], "path": "<pattern>",
 "channel": "<channel>", "status": "<backlog|ignored|counted>",
 "note": "<backlog: what it carries, in the user's words>",
 "reason": "<ignored/counted: why, in the user's words>",
 "shapes": ["<ignored: every shape hash the samples showed>"]}
```

- **Path pattern:** `*` is one segment, and a final `**` is the rest. Make it
  as narrow as the evidence. A broad pattern can hide a new endpoint later.
- **Order:** the first match wins. Put a specific entry before a general one
  that would also match. Check by running `TestRequestChannel` with a case for
  each.
- **Channel:** one of `channels` in the file. A new channel needs the user's
  yes, and the API's `RequestKind` and the UI's channel lists change with it.
  That's a "Build it", not this PR.
- **`counted`:** only if this checkout's catalog has it (`StatusCounted` in
  `aintercept/internal/events/catalog.go`), and never for anything that might
  carry content about a person.
- **Changing an existing entry's status** is fine with the user's yes. Say in
  the PR what it was.

### 2. Tests

For each entry, a case in `TestRequestChannel`
(`aintercept/internal/events/catalog_test.go`). For `counted`, also one in
`TestCounted`. For `ignored`, the shapes must be 16 hex characters
(`TestCatalog_IgnoredShapesWellFormed`).

### 3. The client-event registry

For the analytics findings the user merged:

```sh
python3 -I scripts/client_event_registry.py aintercept/internal/events/client_events <dir>
```

`<dir>` holds this run's `schema-samples/` objects. Fetch them with
`schema_samples`, write them as gzipped NDJSON under `.cache/coverage-review/`,
and point the script there. Review the diff: key names only, and none that look
like an identifier (a hostname, an email, an id). If one does, leave that event
out and tell the user.

### 4. This skill's own changes

The retrospective's accepted edits, under `.claude/skills/coverage-review/references/`.
Add a line under "Changes" in `checks.md` for each one.

### 5. Regenerate and check

```sh
make regen    # the API's copy of the catalog, the UI's samples
make check
```

If `make check` fails on something this PR didn't touch, say so in the PR and
to the user. Don't fix unrelated things here.

## The PR

**Title:** `Coverage review <YYYY-MM-DD>: <n> catalog entries[, registry][, skill checks]`

**Body:**

```markdown
## Catalog

| Entry | Endpoint | Status | Why (the reviewer's words) |
|---|---|---|---|
| `<id>` | `<METHOD> <host><path>` | <status> (<was: …>) | <reason or note> |

## Client events

<n> event names, <m> with new fields: <sources>. Key names only; reviewed for identifiers.

## Skill checks

- `<check>`: <what changed>, because <the run's finding>.

## Issues filed this run

- #<n> <title>

`make check`: <passed / what failed and why it isn't this PR>.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
```

No real identifiers and no content (the skill's Rules), in the body or the
commits.
