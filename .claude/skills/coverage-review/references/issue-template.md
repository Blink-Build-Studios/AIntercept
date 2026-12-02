# Issue template

One issue per "Build it". An implementer must be able to do the work from the
issue alone: no question back, no access to the deployment.

**Before filing:**
- Search the open issues (`gh issue list --search "<endpoint or event>"`). If
  one matches, add this run's evidence as a comment there.
- Check the issue against the skill's Rules: no real identifiers, no content.

**Title:** what's built, in the repo's style, for example
`claude.ai: parse the remote session event stream (session_events)`.

**Labels:** `enhancement`, or `bug` when a parsed endpoint regressed.

**Body:**

```markdown
## What and why

<What the traffic carries that AIntercept doesn't read, and what the user said it's for (the
interview). One paragraph.>

## Evidence (from a deployment, <YYYY-MM-DD>)

| | |
|---|---|
| Endpoint | `<METHOD> <host><normalized path>` (catalog: `<id>` / not in the catalog) |
| Client | `<source>` <client_mode> <versions seen> |
| Volume | <calls>/day, <credentials> credentials, since <date> |
| Today | <what AIntercept does: unrecognized / backlog / parsed with gap `<reason>`> |

### Shape (key paths and types, no values)

Request:
<key paths, one per line, as the sample's skeleton gives them: `a.b[].c: str`>

Response (or stream events: each event type and its key paths):
<key paths>

## What to build

1. **Corpus first** (`docs/PROVIDERS.md`, "Adding a case"): capture <the cases: e.g. a plain
   call, one with attachments, an error, …> with `aintercept capture-fixture`. Each case goes in
   failing, under `aintercept/internal/events/testdata/captures/<provider>/<client>/<shape>/`.
2. <The extraction: which file (e.g. `aintercept/internal/events/<file>.go`), which fields it reads
   into which columns or JSON (name each one), and the edge cases the shape shows.>
3. <Pipeline/API/UI, if the user wants it shown: tables, rollups (precomputed, CLAUDE.md), routes,
   components with a story per state and `requirements.json` entries.>
4. Catalog: `<id>` becomes `status: parsed` (`endpoints.json`, then `make regen`).
5. `docs/harness-parity.md`: <the row to add or change>.

## Acceptance

- [ ] <Each field above is extracted from each corpus case, asserted in `expect.json`.>
- [ ] <What appears where, if shown.>
- [ ] Nothing new in the schema samples for this endpoint (it's parsed, with no gap).
- [ ] `make check` passes.

## Not in scope

<What the user said to leave out.>

---
Filed by the coverage-review skill (`.claude/skills/coverage-review`), run <YYYY-MM-DD>.
```

Fill every `<…>`. If you can't, ask the user before filing; don't leave one in.

## The data-gap form

For **Expose it**: data the run needed and the MCP tools don't reach.

**Title:** `MCP: expose <the data> (<the question it answers>)`, for example
`MCP: expose identity lookup outcomes per resolver (why a credential isn't attributed)`.

**Labels:** `enhancement`.

```markdown
## What the coverage review couldn't answer

<The question, the check or finding it came from, and the decision it would have informed. What
the run did instead (guessed, skipped, asked the user).>

## Where the data is today

| | |
|---|---|
| Kept by | <the component: observer, worker, API, Envoy> |
| In | <file and function, table and columns, endpoint (e.g. the observer's `/stats` `by_resolver`, `internal/identity/stats.go`)> |
| Lifetime | <per pod since start / in Postgres / in the raw files / not kept> |
| Already reachable? | <no / partly: what the `sql` or `raw_*` tools give and what they miss> |

If it isn't kept anywhere, say so: the issue is then an observer or pipeline change first.

## Proposed exposure

- **Tool:** <a new tool `<name>(<args>)`, or a field or filter on `<existing tool>`>.
- **Returns:** <the shape: fields and types>.
- **Limits:** <rows, bytes, time window> (as `docs/MCP.md`'s other tools).
- **Read-only, and what it can't reveal:** <e.g. hashes and hints only, never a credential>.
- **Where it runs:** <the API reads Postgres or the object store; or the data has to be written somewhere the API can read first: say where>.

## Acceptance

- [ ] The tool answers <the question> on a test dataset (`api/tests/test_mcp.py`).
- [ ] It's in `docs/MCP.md`'s table, with its limits.
- [ ] The coverage-review skill's check that needed it uses it (`references/checks.md`), and the query is tested.
- [ ] `make check` passes.

---
Filed by the coverage-review skill (`.claude/skills/coverage-review`), run <YYYY-MM-DD>.
```
