# Harness parity: coding agents

What each coding harness gives us, how it maps onto AIntercept's common schema, and
where AIntercept stands. Keep this current: when a capture shows a new field or a
harness ships a feature, update its cell; when AIntercept starts or finishes support,
update the last two columns. Browsers (ChatGPT web, claude.ai) get their own table
when that work starts. Adding a provider or a harness: `docs/PROVIDERS.md` lists every
place it touches.

The architecture it tracks: the proxy captures raw traffic unchanged; one rollup per
harness turns it into the common shaped tables (person, device, session, prompt,
model call, tool call, event, coverage, limits, capabilities), each row tagged with
its provider and product plus an `ext` bag for what only that harness has; the API
and UI read the common shape.

**Cells.** What the harness sends and where it comes from. `—`: the harness doesn't send it.

**Mapping.**
- **common:** one generic source serves every harness.
- **mapped:** the same concept, each harness its own source (its rollup's job).
- **bespoke:** one harness only (lives in `ext`, shown in a provider-specific place).

**AIntercept.**
- **shown:** in the UI.
- **served:** the API serves it; the UI doesn't show it yet.
- **extracted:** in the shaped data, not yet in the UI.
- **captured:** in raw capture only.
- **missing:** not captured, or captured but unparsed.

Evidence: Claude Code from the capture since 2026-11-02. Codex CLI 0.164 (TUI 0.167) from runs
through the proxy on 2026-11-02 and 2026-11-08: 2,387 requests, 29 threads, 184 model
turns. The runs covered exec, TUI, resume, fork, review, subagents, MCP, web search,
images, interrupts and a second model. Last reviewed 2026-11-08.

**Analytics are raw only (owner decision, 2026-11-16).** Claude Code's `tengu_*` and Codex's `codex_*` analytics
posts stay in the raw files, but nothing from inside them reaches Postgres (docs/PIPELINE.md §3.2): an
analytics post is a call like any other. Below, a cell that said "analytics" is **captured** (raw only), and
what AIntercept shows comes from the model calls themselves. Why: analytics arrive on the client's schedule and
name other sessions and prompts, so rollups fed by them had to be recomputed across whole prompts and sessions,
and a long turn's refresh never finished. Costs are dropped (no price table).

## Identity

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Person (account) | `account_uuid` (request metadata, OAuth; analytics: captured) | `chatgpt-account-id` header, `account_uuid` | mapped | shown / served (linked by email, only between accounts a provider has named: `accounts.verified_ns`) |
| Name, email | `/api/oauth/profile`, `/api/claude_cli/bootstrap` responses | JWT claims on every call (email, name, plan, user id) | mapped | shown / served (accounts table; a lookup's value outranks the traffic's, and People shows only a named account's) |
| Credential's owner (verified) | OAuth token: looked up at `/api/oauth/profile` on its first call per pod, and learned from the client's own profile/bootstrap calls; API key: its org (`/v1/organizations/me`), and its creator with the admin directory; any other `sk-ant-` kind sent as a key: its org from the same lookup when it answers, its token kind (`sk-ant-admin01`) recorded either way; a cloud session's worker token (`sk-ant-si…`, a bearer on `/v1/code/sessions/{cse_id}/worker…`): its org, from its session's `GET …/worker` (the `anthropic-organization-id` header every worker call's 200 carries), never a person. A request carrying both `x-api-key` and a bearer is the key's (Anthropic authenticates with it), recorded as `credential_conflict` | JWT claims, confirmed by `/backend-api/wham/accounts/check`, whose entries name each workspace by `id` (the id `chatgpt-account-id` carries) | mapped (`internal/identity` resolvers) | Interceptor `Identity` (`email_source CREDENTIAL`) / `credentials` table, with every lookup's outcome: served (`/attribution`, the share of model calls named to a person and the credentials without one; UI: follow-up) |
| Org / workspace | `organization_uuid`, `x-organization-uuid`; a cloud session's worker calls' `anthropic-organization-id` response header | the ChatGPT account id is the workspace: the `chatgpt-account-id` header, the token's `chatgpt_account_id` claim and the accounts check's entry `id` are one id (not the entry's `account_user_id`) | mapped | shown / captured |
| Plan, limits | `utilization7d`, overage (rate-limit headers) | `x-codex-plan-type`, 5 h and weekly windows (used %, reset), credits | mapped | shown / served (`agentLimits`) |
| Device | `device_id` (request metadata); env (platform, arch, terminal, shell) in analytics: captured | `installation_id` + user-agent OS/arch | mapped | shown (no platform, terminal, shell) / extracted |
| Client version | user-agent `claude-cli/…` | user-agent + `originator`: `codex_exec` (non-interactive), `codex-tui` (interactive), `codex_cli_rs`, `codex-mcp-client`; OS, arch, terminal in the user-agent | common | shown / served (`client`, `clientVersion`) |

The Claude desktop app and claude.ai in a browser carry a `sessionKey` cookie
instead of a token: its owner is looked up at `claude.ai/api/account` (case
[account](../aintercept/internal/events/testdata/captures/anthropic/claude-desktop/account/)),
the same way as Claude Code's OAuth token. Their chat reaches the Interceptor
(below, "claude.ai"); the shaped tables don't map it yet.

## Sessions and prompts

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Session | `x-claude-code-session-id` | `thread_id` / `session_id` (headers, client metadata) | mapped | shown / served |
| Resume / fork | new session id per resume | `history_initialization` (`new`, `warm_fork`, `cold_fork`, `cold_resume`), `forked_from_thread_id`, `forked_from_ordinal_exclusive` | bespoke (Codex) | — / served (`origin`) |
| Session title | first prompt / repo | generated by a separate small-model call (`thread_source: thread_title`) | mapped | shown / missing (the title is response content; the call is hidden) |
| Code review | — (a prompt like any other) | `codex exec review`: review subagent threads (`subagent_kind: review`) | bespoke (Codex) | — / served (`origin.kind: review`) |
| Subagents | `x-claude-code-agent-id` / `-agent-type` within a prompt | child threads: `parent_thread_id`, `parent_turn_id`, `subagent_kind`, `agent_name`; headers `x-codex-parent-thread-id`, `x-openai-subagent` | mapped | shown / served (`origin`, `children`; nested in the sessions list) |
| Prompt (turn) | `x-claude-code-prompt-id` on its requests (a turn is only what its requests carry); its number is its place in the session | `turn_id`, `root_turn_id`, `turn_trigger` (`exec`, `user`); `codex_turn_event`: captured | mapped | shown / served (`turnReport` null) |
| Prompt text | the new messages of the turn's first main-class request: the person's words, and each harness piece (system messages, reminders, notes) a typed part named by `convo.HarnessNotes` (`prompts.parts`); size is the words' whole length | `response.create` input: user `message`, developer and context blocks as typed parts | mapped | shown (the person's words; a turn a system message opened has no text, its parts stored) / shown |
| Repo | repo, branch, head sha, cwd (analytics, git env) | `workspaces` (path, `latest_git_commit_hash`, `has_changes`), cwd from the environment block | mapped (Codex has no branch) | shown / served (`repo`, `commit`, `facts.cwd`) |
| Permission / sandbox | permission mode (analytics) | `approval_policy`, `sandbox_mode` / `sandbox_policy` | mapped | shown (header: approvals bypassed) / served (`facts`); the timeline lanes are removed (§11Q) |
| Friction | interrupted: the harness's `[Request interrupted by user…]` note in the next turn's request, or a call that stopped on an interrupt; frustrated, destructive: analytics, captured | interrupts (`incomplete:interrupted`; `<turn_aborted>` in the next turn), steers, command exit codes | mapped (partial) | shown (interrupted only) / shown (interrupted) |
| Presence (focus, sleep) | analytics | — | bespoke (Claude Code) | removed (handoff §11Q) / — |
| Recaps, compactions | analytics | — | bespoke (Claude Code) | captured / — |
| Experiments, flags | GrowthBook / Statsig | `x-codex-beta-features` (a list) | bespoke | shown / captured |

## Model calls

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Transport | `POST /v1/messages`, HTTP SSE | `response.create` on a WebSocket (`/backend-api/codex/responses`), HTTP fallback. Codex 0.166 sent only HTTP in two capture windows; its replies carry no `content-type` (an event stream, sniffed) | mapped | shown / served (each turn its own request); Interceptor: replies read whatever their headers say |
| Model, effort | model; `output_config.effort`; `thinking.type` (adaptive) | model; `reasoning.effort`; `service_tier` (the response's: `auto`; no request sets it) | common (model) / mapped | shown / served (`effort` per call and session); Interceptor: `OPTION_EFFORT`, `OPTION_THINKING`, `OPTION_SERVICE_TIER` (`RequestInfo.options`, a WebSocket turn's in `OnTurnStart`) |
| Speed, priority tier | fast mode: `"speed": "fast"`, sent only when on (none captured); the response's `usage.speed` (`standard` on every model call) and `usage.service_tier` (`standard`). The `anthropic-beta: fast-mode-…` header says the client can, not that it is | `service_tier` (none captured) | mapped | extracted (`speed`, `service_tier` per call); Interceptor: `OPTION_SPEED`, `OPTION_SERVICE_TIER`, asked for and served, and an Error refuses them per person |
| Tokens | input, output, cache read, cache write | input, output, cache read, reasoning | common | shown / served (a response past 512 KB lost its usage until the observer kept final events, `INTERCEPTION_ISSUES.md` P6, and a final event the cap cut through, often Codex's `response.completed`, until it was kept whole; `usageMissing` says why) |
| Rejected calls | API 400s in 27–40% of model calls (thread resume with no new messages, system-first and directive-only forms), from 2.1.308 | — | common | the provider's error type and message on the call (`calls.error`) |
| Cost | cost in USD (analytics) | — | bespoke (Claude Code) | dropped (null) / — |
| Stop reason | `stop_reason` | `response.completed` / `incomplete` / `interrupt.accepted` | mapped | shown / extracted |
| Call class | `x-claude-code-request-class` (main, auxiliary…); title (`<session>`) and suggestion (`[SUGGESTION MODE:`) side requests by their notes | `request_kind` (`turn`, `prewarm`); title calls (`thread_source: thread_title`) | mapped | shown (side requests hidden: `title`, `suggestion`) / served (`hiddenKind`, `hiddenCalls`) |
| Chaining | message ids | `previous_response_id`, `prompt_cache_key` | mapped | shown / extracted |
| Timing (TTFT, duration) | proxy timing | proxy timing; `responsesapi.websocket_timing`; turn `sampling_ms`; OTel `codex.turn.ttft` / `ttfm` / `e2e_duration_ms` | common | shown / extracted |
| Context, compaction | context tokens per call, compaction events | cached tokens; turn `compaction_ms` | mapped (partial) | shown / captured |
| The harness's text in the conversation | `system`-role messages mid-conversation (in 60–62% of requests since at least 2.1.250: tools added with `tool_addition` blocks from 2.1.308, a file changed, a background task done); in user turns `<system-reminder>`, `[Request interrupted by user…]`, the mid-turn note around the user's words, `<session>` and `[SUGGESTION MODE: …]` side requests, bash mode's `<bash-stdout>` / `<bash-stderr>`, a skill's body ("Base directory for this skill: …"), `<local-command-stdout>` and `<local-command-caveat>`, `[Image #n]` placeholders ahead of the words | `developer` messages (permissions); `<environment_context>`, `<user_instructions>` in user items; roleless `configuration_update` (in about 70% of requests), `compaction_trigger` and `compaction` (about 30%) items | mapped | Interceptor: `ROLE_SYSTEM`; a `tool_addition` a `ToolAdded` part naming the tool; the user's words (mid-turn, after image placeholders, `<bash-input>`, `<pasted_content>`) a prompt; a `compaction` or unknown item `ROLE_UNSPECIFIED`, opaque |
| Chained requests with no new messages | `thread` chaining in 44–47% of requests (from 2.1.308); 24–34% add no message | `previous_response_id` | mapped | Interceptor: no `OnRequest` (counted, `no_new_messages`); `OnCallStart` and the reply's callbacks as for any call |

## Tools

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Tool calls | `tool_use` blocks in responses | `custom_tool_call` / `function_call` items in the stream | mapped | shown / extracted (`tool_uses`) |
| Tool list (offered) | the request's `tools` (built-in and `mcp__server__tool`), every request | the request's `tools` | mapped | shown (handoff §11S: ToolsOfferedUsed, `N tools used of M offered`, how often the main thread's list changed) / shown |
| Failed calls | HTTP status ≥ 400 (API errors, 529 overloads), or no response | the same | common | shown (§11S: friction `!`, Steps `N failed`, People's Failed) / shown |
| Shell | `Bash` | `exec`, `exec_command` | mapped | shown / extracted |
| Command result | exit code or error from the tool result the next request carries back (recorded content); duration: analytics, captured | exit codes from the `*_call_output` the next request carries back; `codex_command_execution_event`: captured | mapped | shown (full mode) / shown (full mode) |
| File edits | `Edit`, `Write`, `MultiEdit` | `apply_patch`; `codex_file_change_event`; accepted lines | mapped | shown / captured |
| MCP | `mcp__server__tool`; servers from analytics | `mcp__server__tool`; `codex_mcp_tool_call_event`; `/backend-api/ps/mcp` | mapped | shown / extracted |
| Subagent tools | `Task` / agent tool | `spawn_agent`, `send_message`, `wait_agent` | mapped | shown / extracted |
| Web search | `WebSearch` / server tool | `web__run`; `codex_web_search_event` (query count, action) | mapped | shown / extracted |
| Images | pasted images | `-i` input images, `view_image` | mapped | shown / captured |
| Plugins, skills, hooks | skills, hooks (analytics) | plugins (`/backend-api/ps/plugins/*`) | bespoke | shown / served (the catalog channel) |

## Turns and work (handoff §11R)

The Session and Person pages lead with turns and the work each did. A turn is a prompt and every step (model
call) it started. Work comes from each step's own tool calls (`aintercept/internal/refresh/prompts.go`
`stepItems`): names and counts always (`tool_uses`), and in full mode their commands, files, patches and the exit
codes their results carry back in a later request, by tool call id.

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Reads | `Read`, `Grep`, `Glob`, `LS` tool calls; the file from the tool input (`file_path`), its type from its extension | `fs/read_*` tools | mapped | served (`work.reads`, `readFiles`, `readTypes`; files and types in full mode) / served |
| Edits | `Edit`, `Write`, `MultiEdit` tool calls; file and lines from the input (old and new strings, content) | `apply_patch` (each patch's files and +/− lines) | mapped | served (`edits`, `editedFiles`, `editTypes`, `linesAdded`, `linesRemoved`; full mode) / served |
| Commands | `Bash` input's command line: each command's program (`npm test`), with the exit code from its result | `exec` scripts' and `exec_command`'s commands, with the exit codes from their outputs | mapped | served (`commands`: program, runs, failed, last exit; full mode, else runs only) / served |
| Subagents | `Agent`/`Task` tool calls (`subagent_type` from the input); subagent steps by `x-claude-code-agent-id` | subagent threads (their own sessions), under the parent's turn running when they started | mapped | served (`subagents`) / served |
| Web, MCP | `WebSearch`, `WebFetch`; MCP tools (`mcp__server__tool`) | `web__run`, MCP tools | mapped | served / served |
| Commits, pushes | `git commit` / `git push` commands | the same | common | served (`commits`, `pushes`; PRs and the head range came from analytics: captured) / served |
| Last test | analytics | — | bespoke (Claude Code) | captured (`outcome.lastTest` null) / — |
| Turn cost | analytics | — | bespoke (Claude Code) | dropped (null) / — |
| Step kinds | each step's first tool call | `tool_uses` (`exec_command` runs, `apply_patch` edits; `exec`, the script wrapper, by its commands) | mapped | served (`groups`) / served |

## Telemetry and coverage

| Concept | Claude Code | Codex | Mapping | AIntercept (Claude Code / Codex) |
|---|---|---|---|---|
| Own analytics | `/api/event_logging/v2/batch` (`tengu_*`) | `/backend-api/codex/analytics-events/events`, 10 types: turn, thread initialized, command execution, file change, MCP tool call, web search, collab agent, dynamic tool, accepted line fingerprints | mapped | captured (raw only; the post is a call row) / captured |
| Metrics | — | OTel metrics to `ab.chatgpt.com/otlp/v1/metrics`, about 90 series: turn TTFT/e2e, tool calls, startup phases, MCP discovery, plugins and skills cache, sqlite, websocket, TUI start | bespoke (Codex) | — / extracted (a metrics channel; the calls carry no account, so they aren't yet tied to a person) |
| Coverage (reported vs captured) | analytics count the model calls | turn events count sampling requests | mapped | dropped (proxy-bypass detection read analytics) / — |
| Network, bypass | from the proxy | from the proxy | common | shown / shown |

## Cases in the capture corpus

Each row above that AIntercept reads from the traffic has a real, anonymized
call in the capture corpus (`docs/PROVIDERS.md`, "The test rule"), under
[`aintercept/internal/events/testdata/captures/`](../aintercept/internal/events/testdata/captures/).
What no capture shows yet is in its `KNOWN_GAPS`. The account's own state
(plan, limits, rate-limit values) is replaced in every case: a case asserts
where the code reads it, not the account's numbers.

| Row | Claude Code | Codex |
|---|---|---|
| Person, name, email; credential's owner | [account-profile](../aintercept/internal/events/testdata/captures/anthropic/claude-code/account-profile/), [account-bootstrap](../aintercept/internal/events/testdata/captures/anthropic/claude-code/account-bootstrap/); a cloud session's worker: [worker](../aintercept/internal/events/testdata/captures/anthropic/claude-code/worker/) (its lookup, the org only) | JWT claims on every call; [accounts-check](../aintercept/internal/events/testdata/captures/openai/codex/accounts-check/) |
| Org / workspace | [account-plugins](../aintercept/internal/events/testdata/captures/anthropic/claude-code/account-plugins/); [worker-heartbeat](../aintercept/internal/events/testdata/captures/anthropic/claude-code/worker-heartbeat/) (a worker call's org header) | the account header on every call; [accounts-check-workspace](../aintercept/internal/events/testdata/captures/openai/codex/accounts-check-workspace/) (a workspace is its entry's `id`) |
| Plan, limits | rate-limit headers on every model call | [usage](../aintercept/internal/events/testdata/captures/openai/codex/usage/); `codex.rate_limits` on every WebSocket turn |
| Session, prompt, subagents | [model-stream-tools](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-stream-tools/) (a subagent) | [model-ws-fork](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-fork/), [model-ws-tools](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-tools/) (subagent threads) |
| Session title | [model-title](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-title/) | [model-title](../aintercept/internal/events/testdata/captures/openai/codex/model-title/) |
| Transport | [model-stream](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-stream/), [model-json](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-json/) | [model-ws](../aintercept/internal/events/testdata/captures/openai/codex/model-ws/), [model-http](../aintercept/internal/events/testdata/captures/openai/codex/model-http/) |
| Options (effort, thinking, speed and tier served) | [model-thinking](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-thinking/), every model case's response; fast mode: none (`KNOWN_GAPS`) | [model-http](../aintercept/internal/events/testdata/captures/openai/codex/model-http/), every WebSocket case's turns (`OnTurnStart`); a requested tier: none |
| Model, effort, tokens, stop reason | every model case; [model-thinking](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-thinking/), [model-websearch](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-websearch/) | every model case; [model-ws-interrupted](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-interrupted/) |
| Rejected calls | [error-400](../aintercept/internal/events/testdata/captures/anthropic/claude-code/error-400/), [error-404](../aintercept/internal/events/testdata/captures/anthropic/claude-code/error-404/), [error-503](../aintercept/internal/events/testdata/captures/anthropic/claude-code/error-503/), [model-disconnect](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-disconnect/) | [error-400](../aintercept/internal/events/testdata/captures/openai/codex/error-400/) |
| Call class (side requests) | [model-title](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-title/) | [model-ws-prewarm](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-prewarm/), [model-title](../aintercept/internal/events/testdata/captures/openai/codex/model-title/) |
| The harness's text in the conversation | [model-system-role](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-system-role/), [model-thread-create](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-thread-create/) (`tool_addition`), [model-interrupted](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-interrupted/) | [model-http](../aintercept/internal/events/testdata/captures/openai/codex/model-http/) (developer messages, `configuration_update`), [model-ws-fork](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-fork/) (`agent_message`) |
| Chained requests with no new messages | [error-400](../aintercept/internal/events/testdata/captures/anthropic/claude-code/error-400/) (a continue with none, rejected), [model-thread-continue](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-thread-continue/) | [model-ws-prewarm](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-prewarm/) |
| Tool calls; tool list | [model-stream-tools](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-stream-tools/), [model-mcp-tools](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-mcp-tools/) | [model-ws-tools](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-tools/) (an exec script), [model-ws-function](../aintercept/internal/events/testdata/captures/openai/codex/model-ws-function/) |
| Images | [model-image](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-image/) | — |
| MCP, web search | [model-mcp-tools](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-mcp-tools/), [model-websearch](../aintercept/internal/events/testdata/captures/anthropic/claude-code/model-websearch/) | [mcp](../aintercept/internal/events/testdata/captures/openai/codex/mcp/), [mcp-204](../aintercept/internal/events/testdata/captures/openai/codex/mcp-204/) (a notification answered `204`, no body), [web-search](../aintercept/internal/events/testdata/captures/openai/codex/web-search/) |
| Own analytics, metrics | [analytics](../aintercept/internal/events/testdata/captures/anthropic/claude-code/analytics/) | [analytics](../aintercept/internal/events/testdata/captures/openai/codex/analytics/), [metrics](../aintercept/internal/events/testdata/captures/openai/codex/metrics/) |
| Plugins, flags, catalog | [flags](../aintercept/internal/events/testdata/captures/anthropic/claude-code/flags/), [account-plugins](../aintercept/internal/events/testdata/captures/anthropic/claude-code/account-plugins/) | [catalog-models](../aintercept/internal/events/testdata/captures/openai/codex/catalog-models/), [catalog-plugins](../aintercept/internal/events/testdata/captures/openai/codex/catalog-plugins/) |

## Open work

- Override mode (docs/OVERRIDE.md): each harness's base URL setting is documented but not yet verified
  against a capture (Claude Code's `ANTHROPIC_BASE_URL`; Codex's `chatgpt_base_url` and `OPENAI_BASE_URL`,
  and its `responses` WebSocket through the alias). An override call is recorded as its upstream's, so
  every row above holds for it; the corpus's `*-override` twins are TODO (`KNOWN_GAPS`).
- The UI for Codex (handoff §11J, CompAgents): the API serves the fields above; the screens are being built.
- Shell and timezone (`facts.shell`, `facts.tz`) and Codex's generated title come from content (the environment block, the title call's response), which the API never reads (BUILD_PLAN §2).
- Codex's drawer: a WebSocket turn opens on its own id; its decoded frames aren't shown yet.
- A Codex WebSocket turn has no detail (its commands, patches, prompt text): the records assembler reads
  detail from an HTTP call's bodies only (the corpus's WebSocket cases have none; the HTTP case has it).

## claude.ai (the browser and the Claude desktop app)

The Interceptor's claude.ai support (docs/INTERCEPTOR.md, "claude.ai").
Evidence: the capture, 2026-11-16 to 12-01 (1,122 `PerformAction`,
631 `StreamTimeline` calls with bodies; 99% from the desktop app), and 34 REST
completions from a browser, 2026-11-02 to 11-10, captured without bodies (their
request keys from the schema samples). Shaped tables: not mapped yet; the
column below is the Interceptor's.

| Concept | Connect-RPC (desktop app; the browser since mid-November) | REST (`…/chat_conversations/<id>/completion`) | Interceptor |
|---|---|---|---|
| Transport | `PerformAction` (unary, `application/proto`) carries the send; the reply streams on `StreamTimeline` (Connect server stream, labelled `text/event-stream` or `application/connect+proto`, gzip per envelope), one per open window | one call: JSON request (often gzip-compressed), SSE reply | read by path; envelopes asked for plain |
| Prompt, attachments, files | send fields 2.3, 2.15 (inline text), 2.4 (file ids) | `prompt`, `attachments[].extracted_content`, `files[]` | `ROLE_USER` text, media; Replace on the prompt |
| Message ids | send 2.1 (the user's), 2.2 (the assistant's, allocated by `PrepareSend`) | `turn_message_uuids` | claude.ai's own on every message |
| Model, settings | send 2.57/2.7 `{2: model}`; thinking mode and effort in the conversation's settings | `model`, `effort`, `thinking_mode` | the model in `OnCallStart`; no options yet |
| Reply text | deltas (`upd.2.2`) and full copies of the block (`ent.5.9`) | Anthropic events (unverified) | decided piece by piece; full copies and citations rewritten |
| Thinking | summaries only (kind 1 blocks) | — | opaque |
| Tool calls | tool blocks (kind 3: name, input key/values, result); control requests (approval, AskUserQuestion) | tool_use blocks; `pending_client_action`, `tool_approval` | advisory; the decision is a tool result (Replace to `deny`) |
| Device signatures | the desktop app's first send after it opens a conversation (2.35/2.37), then its signature of the new user message (`PerformAction` 21) | — | replaced like any send (checked live: signing and the next turn work) |
| Errors | Connect: unary `{code, message, details}`; stream end-of-stream error | unverified | Error written as each |

