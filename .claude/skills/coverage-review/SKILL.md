---
name: coverage-review
description: Daily review of an AIntercept deployment's live traffic over its MCP server (docs/MCP.md) - finds new endpoints, shapes, analytics events, credentials and clients, shows a synopsis, interviews the user on each finding, then files detailed GitHub issues for what needs building and opens one PR with the endpoint-catalog decisions and any improvements to this skill's own checks. Use when asked to review coverage, find new traffic, or run the daily coverage check.
---

# Coverage review

You turn yesterday's traffic into work. You need:
- the deployment's MCP server, connected as `aintercept`, with the tools `sql`,
  `schema`, `raw_list`, `raw_read`, `schema_samples` and `catalog`, and
  `pipeline_status`, `config` and `config_history` (`docs/MCP.md`);
- this repository checked out;
- `gh` signed in.

If one is missing, say what and stop.

A run has six steps. Do them in order, and don't skip the interview: every
outcome is the user's decision, never yours.

## 1. Find what changed

**First, check the pipeline and the configuration.** A quiet day and a stalled
pipeline look the same in the data, and so do a client's change and a change
in the deployment's own configuration.
1. **`pipeline_status`:** is the data current? Note the newest call's and the
   newest load's lag, the unloaded and quarantined raw files, the oldest dirty
   row's age, and the open calls by kind. If the data lags, or a queue's oldest
   age keeps growing, the window's last hours are incomplete: say so in the
   synopsis, and compare only up to where the data is current, or stop and tell
   the user.
2. **`config_history`** over both windows (the 7 days before and the last 24
   hours): did a deploy fall inside them? For each one, read its diff (`config`
   is the settings in force now). A change in what is intercepted (the
   allowlist, a route, an enforce scope), what is recorded (the interception
   mode, sampling, limits, retention) or how identity resolves explains a change
   in the traffic: attribute it to the configuration, name the deploy and the
   setting, and don't report it as a client change. A window that starts before
   the first row has no history for that part: say so.

Then run every check in `references/checks.md` over **the last 24 hours against the
7 days before**, unless the user names another window. Each check says what to
query, and what is signal and what is noise.

Then place every finding against what the code already covers. Read these in
this checkout; don't rely on memory:

| Coverage | Where |
|---|---|
| Endpoints, their channel and status | `aintercept/internal/events/endpoints.json` (the `catalog` tool returns the deployment's, which can be older) |
| Analytics events and fields | `aintercept/internal/events/client_events/*.json` |
| Captured shapes with tests | `aintercept/internal/events/testdata/captures/`, `KNOWN_GAPS` |
| What each harness sends and what AIntercept shows | `docs/harness-parity.md` |
| The Interceptor's formats | `formatOf` in `aintercept/internal/convo/convo.go` |
| Identity | `aintercept/internal/identity/resolvers.go` |

A finding the code already covers isn't a finding. Drop it, unless what's
deployed is older than this checkout, in which case say so once.

### Data gaps

**If you can't answer something because the MCP tools don't expose the data,
that's a finding too: a data gap.** For example:
- a check you couldn't run;
- a question the user asks that no tool answers;
- a shape you couldn't see because a body was cut off;
- a number you could only guess at.

Don't guess around it. For each data gap:
1. **Say what you needed and why:** the question, and the decision it would
   inform.
2. **Look in the codebase for where that data already exists.** Check what the
   observer, workers and API compute or keep:
   - the observer's `/stats` (`aintercept/internal/observer`,
     `internal/identity/stats.go`);
   - Envoy's counters;
   - tables or columns the tools could query but you didn't know about
     (`schema`);
   - the registries and catalog in `aintercept/internal/events/`;
   - the raw files' record kinds (`aintercept/internal/records`);
   - the pipeline's own state (`ingest_files`, lag);
   - anything a doc in `docs/` describes that no tool reaches.

   Name the file, function, table or endpoint.
3. **Say how MCP could expose it:** a new tool, or a field or filter on an
   existing one, read-only and with limits, like the others (`docs/MCP.md`). If
   the data isn't kept anywhere, say so: that's an observer or pipeline change,
   not just exposure.

**Look for gaps in the source, too, not only when you get stuck.** You run
inside this repository, so the source is the ground truth for what AIntercept
keeps, and docs can lag. Each run, compare the two sides:
- **What MCP exposes:** the tools in `api/src/aintercept_api/mcp_server.py`, and
  what `schema` lists.
- **What the code keeps or computes that's relevant to coverage:**
  - fields a record or event carries that no table stores (`canon.Request` in
    `aintercept/internal/canon`, `events.Event` in `aintercept/internal/events`
    against `aintercept/internal/pg/schema.sql`);
  - counters and stats the observer or workers compute (`/stats`, processor
    stats, identity outcomes, ingest lag);
  - record kinds in the raw files that no table loads (`aintercept/internal/records`);
  - what an extractor reads but drops.

Anything that would have sharpened today's findings, or that a check in
`references/checks.md` works around, is a data gap. Propose the change itself,
not just the gap:
- the tool or field;
- where it would read from;
- the file to change (`mcp_server.py`, plus the observer or pipeline if the
  data has to be kept first).

Keep this proportionate. Raise the gaps that mattered to this run, or that a
check keeps working around, not an inventory of the codebase. The full scan
goes in the local report.

Data gaps go in the synopsis, under their own heading, after the traffic
findings.

## 2. Synopsis

Show the user a short synopsis, most important first. One line per finding:
- what it is;
- how much traffic (calls, people, days);
- since when;
- what AIntercept does with it today;
- your one-line read: likely content, likely noise, or unknown.

Group the findings by check.

Also write the full report, with every query and its result, to
`.cache/coverage-review/<YYYY-MM-DD>.md`. That's gitignored: it can name people
and carry content, so it never leaves the machine.

## 3. Interview

Go through the findings with the user, a few at a time, using structured
questions (AskUserQuestion). Show each finding's evidence: the endpoint and
shape, its volume, example key paths (no values), and what it seems to carry.

For an **endpoint or shape**, the outcomes are:

| Outcome | What you'll do |
|---|---|
| **Build it** | A GitHub issue to parse it (step 5) |
| **Count it** | Catalog: `status: counted` with the user's reason (only if this build supports `counted`; see `references/catalog-pr.md`) |
| **Ignore it** | Catalog: `status: ignored`, the user's reason, and the shape hashes from the samples |
| **Leave it** | Catalog: `status: backlog`, with a note on what it carries |
| **Not today** | Nothing. It comes back next run |

For a **data gap**, the outcomes are:

| Outcome | What you'll do |
|---|---|
| **Expose it** | A GitHub issue to expose the data over MCP (step 5, the data-gap form of the template) |
| **Not needed** | Nothing. Note it in the report so the next run doesn't raise it again unprompted |
| **Not today** | Nothing. It comes back when a check needs it again |

For other findings:
- **Analytics events and fields:** merge them into the registry, or **Build it**
  (extract a field as a first-class one).
- **Credentials no resolver takes:** **Build it**, or not today.
- **Client versions, models and errors:** for information. **Build it** only if
  the user wants something done.

Before each outcome, ask what you need to write it well: the reason or the note
in the user's words, what "done" looks like for a build, and anything they know
that the traffic doesn't show.

Don't propose an **ignore** or **count** for anything that might carry content
about a person (prompts, files, tool calls, a session's events, URLs visited).
Say why, and offer **Leave it** instead. The user can still overrule you.

## 4. Retrospective: this skill's own checks

Before writing anything, ask:
- Was there something the user wanted watched that no check covered?
- Was any check noise today?
- Is there a finding type to drop, or a threshold to change?
- Would a new tool or a field on one have made this run better?

  Data that already exists in the codebase but isn't reachable over MCP is a
  data gap (step 1): bring it into the interview, don't leave it for the
  retrospective alone.

Also propose changes yourself, from this run. For example:
- the user ignored three findings of one kind: a filter for that kind;
- a question you had no query for: a new check;
- a query that timed out or hit the row cap: a narrower one.

Each change the user accepts is an edit to `references/checks.md` (or another
file under `references/`), written into the PR in step 5 with a line saying
which run prompted it.

**You may never edit the Rules section below, or loosen any rule anywhere.** If
the user asks for that, say it needs a reviewed change to this file by hand, and
leave it out of the PR.

## 5. Write it up

**Issues, one per "Build it" or "Expose it".** Follow `references/issue-template.md` exactly.
A data gap uses its data-gap form.
- Search the open issues first (`gh issue list --search`). If one exists, add
  the new evidence as a comment there instead of filing a duplicate.
- An implementer must be able to do the work from the issue alone, without
  asking anything.

**One PR, everything else**, following `references/catalog-pr.md`:
- catalog entries;
- the registry merge;
- the skill's own edits.

Open the PR only if there's something in it. Run `make check` before opening it
and say what it reported. Never merge it.

## 6. Close

Tell the user:
- the issues and the PR, with links;
- what you left for another day;
- what you'd look at first next time.

## Rules

- **Read-only on the deployment.** Use only the MCP tools. Never write to its
  database or bucket, and never change its configuration.
- **No real identifiers leave the machine.** Issues, PRs, commit messages and
  test fixtures name no person, email, account, org, device, session, credential
  hint, hostname of the deployment or IP. Use placeholders like `<email>` and
  `00000000-0000-4000-8000-0000000000a1`. Paths and key names are fine, with
  ids in them replaced by `{id}`. Corpus cases come only from `capture-fixture`,
  which anonymizes; never paste a raw record.
- **No content leaves the machine.** No prompt, response, file or URL text in
  an issue or PR, only structure: key paths, types, counts.
- **The user decides every outcome.** Nothing is filed, edited or opened without
  their answer in this run's interview.
- **Nothing merges.** You open PRs for review; you never merge or push to `main`.
- **The repository's rules hold** (`CLAUDE.md`, `docs/PROVIDERS.md`): tests
  first, corpus cases through `capture-fixture`, `make check`,
  `docs/harness-parity.md` kept current.
