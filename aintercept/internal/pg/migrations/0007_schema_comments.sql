-- +goose Up
-- What each table and column means (#158): the MCP schema tool returns these comments, and an agent
-- querying a deployment has no other way to learn the schema's rules (docs/MCP.md). Every table, and
-- every column of the tables an investigation starts from (api/tests/test_mcp.py COMMENTED), including
-- how calls takes a time window (#157). In place: no reload. COMMENT takes a lock that blocks no reads
-- or writes.

COMMENT ON TABLE goose_db_version IS
    'The migrations applied (goose''s table): the schema''s version is the greatest version_id.';
COMMENT ON TABLE ingest_pods IS
    'Facts: one row per observer run (pod incarnation), its newest record. /status''s lastDataAt, and '
    'the clock the open-call sweep measures against.';
COMMENT ON TABLE calls IS
    'Facts: one row per HTTP call the proxy saw (any host), or per model turn on a WebSocket. Written '
    'by ingest: a start inserts the row and its end fills it in. Times are Unix nanoseconds. A time '
    'window needs NOT synthetic beside its start_ns range (WHERE start_ns >= <from> AND start_ns < '
    '<to> AND NOT synthetic): the B-tree indexes on start_ns alone are partial (WHERE NOT synthetic, '
    'WHERE synthetic, WHERE end_ns IS NULL, WHERE detail IS NOT NULL AND kind = ''model''), and the '
    'unconditional one is BRIN, which rows loaded out of time order make a scan. Also indexed by '
    '(session_id, start_ns), (scope_session_id, start_ns), (prompt_id, start_ns), (key_hash, '
    'start_ns) and (kind, start_ns). Rows older than the retention window are deleted (a chatter '
    'channel''s sooner, with retention.chatterDays: their counts stay in cred_minutes, cred_hours and '
    'cred_days). Over long windows read the rollups: cred_days, cred_hours, account_days, sessions.';
COMMENT ON TABLE accounts IS
    'Facts: one row per account a sighting named (a client''s account response such as Claude Code''s '
    '/api/oauth/profile, or a credential lookup). Each value with an _ns column is the newest '
    'sighting''s. A person is an email group: the accounts sharing lower(email) (indexed).';
COMMENT ON TABLE credentials IS
    'Facts: one row per credential (by key_hash, never the credential), from every lookup''s record: '
    'its verified owner (account_id, org_id, org_name, source, verified_ns: NULL until a lookup or an '
    'observed account response names one, never erased by a failure) and its newest record''s status '
    '(outcome, http_status, attempts, times, type, provider, host, client). Many credentials to one '
    'account. The authoritative owner of a call is credentials.account_id joined on calls.key_hash. '
    'Indexed by account_id.';
COMMENT ON TABLE credential_lookups IS
    'Facts: every credential record, the credential''s lookup log (the credential drawer''s latest '
    'lookups), by (key_hash, ns). Retention trims it by ns.';
COMMENT ON TABLE session_accounts IS
    'Facts: the accounts each session''s visible model calls named (calls.account_id, as reported), '
    'with the first and last call''s time. Indexed by (account_id, first_ns): an account''s sessions.';
COMMENT ON TABLE session_credentials IS
    'Facts: the credentials each session''s visible model calls carried, with the first and last '
    'call''s time. Indexed by (key_hash, last_ns): a credential''s sessions in a window.';
COMMENT ON TABLE account_devices IS
    'Facts: the devices each account''s visible model calls came from, with the newest agent and '
    'version and the first and last call''s time.';
COMMENT ON TABLE session_edges IS
    'Facts: a session''s parent (a Codex subagent or review thread''s, a fork''s). Indexed by '
    'parent_session_id: a session''s children.';
COMMENT ON TABLE dirty IS
    'Bookkeeping: the rollup rows to recompute (docs/PIPELINE.md 5.1). The refresher claims the '
    'oldest first, and /lag is the oldest since.';
COMMENT ON TABLE session_minutes IS
    'Rollup: a session''s minute (UTC, ns): its visible model calls (counts, tokens, context, tool '
    'calls), hidden calls, and its Requests tab rows by kind and credential.';
COMMENT ON TABLE session_hours IS
    'Rollup: a session''s hour (UTC, ns), the sums of its session_minutes.';
COMMENT ON TABLE session_minute_keys IS
    'Rollup: the distinct things a session''s minute holds, each with how often (kind, key, n): IPs, '
    'prompts, tools, work (kinds w:...), failed calls, tool lists offered.';
COMMENT ON TABLE session_keys IS
    'Rollup: session_minute_keys summed per hour. A range''s distinct count is count(DISTINCT key) '
    'over its rows.';
COMMENT ON TABLE cred_minutes IS
    'Rollup: a credential''s calls per UTC minute (every call but a probe), by kind, hidden, agent, '
    'agent_call and provider. key_hash '''' is the calls without one. Indexed by minute_ns. A total is '
    'n + r_n (stored plus retired by chatter retention).';
COMMENT ON TABLE cred_hours IS
    'Rollup: cred_minutes summed per UTC hour. Indexed by hour_ns. A total is n + r_n (stored plus '
    'retired by chatter retention).';
COMMENT ON TABLE retired_cred IS
    'Bookkeeping: the credential cells of the calls chatter retention deleted, per minute: what they '
    'counted in cred_minutes while stored (its r_ columns). Emptied by every reload.';
COMMENT ON TABLE cred_days IS
    'Rollup: a credential''s calls per UTC day and provider, from its hours, stored and retired calls '
    'alike: what /attribution reads. key_hash '''' is the calls without one. Indexed by day_ns. The '
    'cheapest place to count a credential''s or a provider''s traffic over days.';
COMMENT ON TABLE steps IS
    'Rollup: one row per visible model call with a prompt (a step of its turn), from that call alone: '
    'tokens, tools, work, interrupts, what its new messages say. Keyed by call_id.';
COMMENT ON TABLE step_keys IS
    'Rollup: what one step adds to its prompt, per (kind, key): s:steps, tokens, interrupts, tool '
    'counts by name, work pieces (w:...).';
COMMENT ON TABLE prompt_keys IS
    'Rollup: a prompt''s step_keys summed (steps: how many steps have the key).';
COMMENT ON TABLE prompts IS
    'Rollup: one row per turn (prompt id) of a session: its time, steps, tokens, tool counts, '
    'interrupts, end, work and text. Indexed by (session_id, t_ns).';
COMMENT ON TABLE prompt_items IS
    'Rollup: the Prompts page''s list of a session: its prompts in order, with its visible calls that '
    'have no prompt interleaved, by seq.';
COMMENT ON TABLE sessions IS
    'Rollup: one row per session with a visible model call (a Claude Code session, a Codex thread): '
    'its times, agent, client, owner, token and call sums, newest values and its turns'' summary. '
    'Recomputed from its hours, keys, prompts and a few lookups on its calls. Indexed by start_ns '
    'where unattributed.';
COMMENT ON TABLE account_days IS
    'Rollup: an account''s activity in one UTC day per agent: the sessions it appears on that were '
    'active that day, and their hours'' sums in the day (the People page''s numbers). Indexed by '
    'day_ns.';
COMMENT ON TABLE counted_calls IS
    'Facts: calls to endpoints the catalog only counts (status counted), never calls rows: one raw '
    'file''s count per endpoint, credential and UTC day. A credential''s day is the sum of its rows. '
    'Indexed by (key_hash, day_ns).';
COMMENT ON TABLE ingest_files IS
    'Bookkeeping: the raw files ingest listed, and when a worker loaded each. loaded_at NULL is still '
    'to load (indexed).';
COMMENT ON TABLE tool_lists IS
    'Facts: each tool list a request carried, once: its tools'' names, sorted and distinct, by the '
    'hash calls.tools_list names it by.';
COMMENT ON TABLE verdicts IS
    'Facts: one row per Interceptor verdict on a call other than a plain accept (and each error), by '
    'its call and record sequence number (docs/INTERCEPTOR_V2.md).';

COMMENT ON COLUMN ingest_pods.incarnation IS
    'The observer run: its start time, random bytes and pod name.';
COMMENT ON COLUMN ingest_pods.last_ns IS
    'Its newest record''s time (Unix ns).';
COMMENT ON COLUMN ingest_pods.at IS
    'When a worker last loaded one of its files (wall clock).';

COMMENT ON COLUMN calls.call_id IS
    'The call: its correlation_id, or correlation_id#turn for a WebSocket turn (ws_turn).';
COMMENT ON COLUMN calls.correlation_id IS
    'The proxy''s id for the HTTP transaction (a WebSocket''s connection, for each of its turns). '
    'raw_read''s correlation_id finds its lines in a raw file.';
COMMENT ON COLUMN calls.session_id IS
    'The client''s session: Claude Code''s x-claude-code-session-id header, a Codex thread id. NULL '
    'when the call names none. Indexed (session_id, start_ns).';
COMMENT ON COLUMN calls.scope_session_id IS
    'The session whose Requests tab lists the call: its own session_id. Indexed (scope_session_id, '
    'start_ns).';
COMMENT ON COLUMN calls.prompt_id IS
    'The turn the call belongs to: Claude Code''s x-claude-code-prompt-id header, Codex''s turn_id. '
    'Indexed (prompt_id, start_ns).';
COMMENT ON COLUMN calls.account_id IS
    'The account the client reports (Claude Code''s metadata.user_id, Codex''s chatgpt-account-id '
    'header): reported, not verified. The credential''s verified owner is credentials.account_id, by '
    'key_hash.';
COMMENT ON COLUMN calls.device_id IS
    'The device the client reports (Claude Code''s metadata.user_id, Codex''s installation_id).';
COMMENT ON COLUMN calls.org_id IS
    'The organization the client names (the x-organization-uuid header).';
COMMENT ON COLUMN calls.agent_id IS
    'Claude Code''s subagent id (x-claude-code-agent-id). NULL on the main thread.';
COMMENT ON COLUMN calls.agent_type IS
    'Claude Code''s subagent type (x-claude-code-agent-type).';
COMMENT ON COLUMN calls.key_hash IS
    'The salted hash of the credential the call carried, never the credential: credentials.key_hash. '
    'NULL for none. Indexed (key_hash, start_ns).';
COMMENT ON COLUMN calls.key_hint IS
    'A masked fragment of the credential (its first and last characters), to tell keys apart by eye. '
    'Not a join key: use key_hash.';
COMMENT ON COLUMN calls.source IS
    'The coding agent that sent it: claude_code or codex, NULL for any other client.';
COMMENT ON COLUMN calls.client_mode IS
    'How the agent was run: Claude Code''s entrypoint from its user-agent, Codex''s originator without '
    'its codex_ prefix (e.g. cli, exec).';
COMMENT ON COLUMN calls.client_version IS
    'The client''s version, from its user-agent.';
COMMENT ON COLUMN calls.kind IS
    'The endpoint''s channel in the endpoint catalog (the catalog tool): model, count, analytics, '
    'auth, ..., unknown for an endpoint it doesn''t list. Set at insert from host, method and path. '
    'Indexed (kind, start_ns).';
COMMENT ON COLUMN calls.request_class IS
    'Claude Code''s x-claude-code-request-class header (main for the main thread, subagent, ...).';
COMMENT ON COLUMN calls.host IS
    'The request''s host. In override mode the upstream it was sent to (alias is the host the client '
    'called).';
COMMENT ON COLUMN calls.method IS
    'The HTTP method.';
COMMENT ON COLUMN calls.path IS
    'The request''s path, its query included.';
COMMENT ON COLUMN calls.status IS
    'The response''s HTTP status. NULL while the call is open, or when no response came.';
COMMENT ON COLUMN calls.error IS
    'Why the call ended without a normal response: a disconnect''s error, or the reason an Interceptor '
    'denied it. NULL otherwise.';
COMMENT ON COLUMN calls.ip IS
    'The caller''s source IP: the downstream peer Envoy saw, or a header the operator trusts.';
COMMENT ON COLUMN calls.transport IS
    'websocket for a WebSocket''s turns, NULL for HTTP.';
COMMENT ON COLUMN calls.ws_turn IS
    'The model turn''s number on its WebSocket connection, from 1. NULL for HTTP.';
COMMENT ON COLUMN calls.start_ns IS
    'When the request''s headers arrived, Unix nanoseconds. NULL for a call seen only by its end (then '
    'end_ns is its time). For a time window add NOT synthetic: the B-tree indexes on start_ns alone '
    'are partial (start_ns WHERE NOT synthetic, WHERE synthetic, WHERE end_ns IS NULL), and the '
    'unconditional BRIN index scans. Compare it with a bigint: a numeric or float bound '
    '(extract(epoch FROM ...) * 1e9 uncast) uses no index.';
COMMENT ON COLUMN calls.response_start_ns IS
    'When the response''s headers arrived (Unix ns).';
COMMENT ON COLUMN calls.end_ns IS
    'When the call ended (Unix ns). NULL while open. Indexed (end_ns) WHERE start_ns IS NULL.';
COMMENT ON COLUMN calls.swept IS
    'The open-call sweep closed it: no end came 6 hours after its start (7 days for a WebSocket) by '
    'the newest record''s clock, so end_ns is the sweep''s. A real end replaces it.';
COMMENT ON COLUMN calls.model IS
    'The model the response names.';
COMMENT ON COLUMN calls.effort IS
    'The reasoning effort the request asked for (Anthropic output_config.effort, OpenAI '
    'reasoning.effort).';
COMMENT ON COLUMN calls.stop_reason IS
    'Why the model stopped (end_turn, tool_use, max_tokens, ...), from the response.';
COMMENT ON COLUMN calls.thread_type IS
    'The request''s thread.type (Anthropic message threads).';
COMMENT ON COLUMN calls.stream IS
    'The request asked for a streamed response.';
COMMENT ON COLUMN calls.service_tier IS
    'The service tier the response names.';
COMMENT ON COLUMN calls.input_tokens IS
    'Input tokens the response reports, cache reads and writes apart. NULL for none (a zero is NULL).';
COMMENT ON COLUMN calls.output_tokens IS
    'Output tokens the response reports. NULL for none.';
COMMENT ON COLUMN calls.cache_read_tokens IS
    'Input tokens read from the prompt cache. NULL for none.';
COMMENT ON COLUMN calls.cache_write_tokens IS
    'Input tokens written to the prompt cache. NULL for none.';
COMMENT ON COLUMN calls.reasoning_tokens IS
    'Reasoning tokens the response reports (OpenAI). NULL for none.';
COMMENT ON COLUMN calls.request_bytes IS
    'The request body''s size on the wire, in bytes.';
COMMENT ON COLUMN calls.response_bytes IS
    'The response body''s size on the wire, in bytes.';
COMMENT ON COLUMN calls.content_encoding IS
    'The response''s Content-Encoding.';
COMMENT ON COLUMN calls.user_agent IS
    'The request''s User-Agent header.';
COMMENT ON COLUMN calls.tool_uses IS
    'The tools the response called: [{name, server, tool, kind, count}]. Recorded without body '
    'capture too.';
COMMENT ON COLUMN calls.tools_list IS
    'The hash of the tool list the request offered: tool_lists.hash.';
COMMENT ON COLUMN calls.detail IS
    'What the call did, read from its bodies: NULL unless the deployment records content. Keys: said '
    '(the request''s new messages, typed), prompt and promptChars (the person''s words), calls (the '
    'tool calls it asked for), results (earlier tool calls'' results it carries back, by id, '
    'GIN-indexed), text (the start of its reply), side, interrupted.';
COMMENT ON COLUMN calls.client IS
    'The request''s allowlisted client headers (session, agent, prompt, organization, user-agent, '
    'Codex''s originator, ...): header name to value.';
COMMENT ON COLUMN calls.provider IS
    'The response''s allowlisted provider headers (request ids, rate-limit status and utilization, '
    'x-codex-* plan and limits): header name to value.';
COMMENT ON COLUMN calls.ext IS
    'What only this call''s agent reports: Codex''s turn metadata (parent_thread_id, subagent_kind, '
    'sandbox_mode, workspaces, ...).';
COMMENT ON COLUMN calls.hidden_kind IS
    'A call the person never sees, kept out of the session''s calls and tokens: prewarm, title or '
    'suggestion. NULL for the rest.';
COMMENT ON COLUMN calls.synthetic IS
    'The observer''s own health-probe traffic. Every count leaves it out. For a time window on calls, '
    'NOT synthetic is also what lets start_ns use its index: (start_ns) WHERE NOT synthetic.';
COMMENT ON COLUMN calls.request_id IS
    'The provider''s request id (its request-id response header).';
COMMENT ON COLUMN calls.client_request_id IS
    'The client''s x-client-request-id header.';
COMMENT ON COLUMN calls.message_id IS
    'The response''s message id. Indexed where set (the drawer''s previous and next).';
COMMENT ON COLUMN calls.parent_message_id IS
    'The response this request continues (a thread''s previous message, OpenAI''s '
    'previous_response_id). Indexed where set.';
COMMENT ON COLUMN calls.raw_key IS
    'The raw file holding the call''s records (raw_read''s key). NULL for a call loaded by canon -load.';
COMMENT ON COLUMN calls.raw_offset IS
    'Where the call''s gzip member starts in raw_key, in bytes (raw_read''s offset).';
COMMENT ON COLUMN calls.raw_len IS
    'The call''s gzip member''s length, in bytes (raw_read''s length).';
COMMENT ON COLUMN calls.inference IS
    'A model call to a provider, whatever the client: the catalog''s model channel, but not a probe, '
    'count_tokens, a Codex prewarm or a read. Written by ingest. False for calls from before '
    'migration 0002.';
COMMENT ON COLUMN calls.alias IS
    'Override mode: the alias host the client called (host is its upstream). NULL for transparent '
    'interception.';
COMMENT ON COLUMN calls.org_check IS
    'Override mode: the org gate''s verdict (allowed, denied, unknown, unchecked, mismatch, skipped). '
    'NULL for transparent interception.';

COMMENT ON COLUMN accounts.account_id IS
    'The provider''s account id.';
COMMENT ON COLUMN accounts.email IS
    'The newest sighting''s email.';
COMMENT ON COLUMN accounts.email_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.name IS
    'The newest sighting''s name.';
COMMENT ON COLUMN accounts.name_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.org IS
    'The newest sighting''s organization.';
COMMENT ON COLUMN accounts.org_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.codex_plan IS
    'The newest Codex plan (x-codex-plan-type) its model calls showed.';
COMMENT ON COLUMN accounts.codex_plan_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN accounts.seen_ns IS
    'The latest sighting or Codex plan (Unix ns).';

COMMENT ON COLUMN credentials.key_hash IS
    'The salted hash of the credential (calls.key_hash), never the credential.';
COMMENT ON COLUMN credentials.key_hint IS
    'A masked fragment of the credential, from its newest record.';
COMMENT ON COLUMN credentials.account_id IS
    'The verified owner''s account (accounts.account_id), from the newest record that named one. NULL '
    'until one does. Authoritative, unlike calls.account_id.';
COMMENT ON COLUMN credentials.source IS
    'How the owner was learned: lookup (the proxy asked the provider) or observed (the account '
    'response to a call with the credential).';
COMMENT ON COLUMN credentials.first_ns IS
    'Its earliest record (Unix ns).';
COMMENT ON COLUMN credentials.verified_ns IS
    'When the owner was learned (Unix ns). NULL with no owner.';
COMMENT ON COLUMN credentials.provider IS
    'The company that serves the host it was seen with (anthropic, openai, ...), from the newest '
    'record.';
COMMENT ON COLUMN credentials.credential_type IS
    'Its type, from the newest record: the resolver''s name (anthropic-oauth-inference for an OAuth '
    'token without the profile scope), anthropic-worker or other.';
COMMENT ON COLUMN credentials.host IS
    'The host it was seen with, without its port, from the newest record.';
COMMENT ON COLUMN credentials.client IS
    'The User-Agent''s first token (product and version) it was seen with, from the newest record.';
COMMENT ON COLUMN credentials.org_id IS
    'The verified owner''s organization id. NULL until a record names one.';
COMMENT ON COLUMN credentials.org_name IS
    'The verified owner''s organization name.';
COMMENT ON COLUMN credentials.outcome IS
    'The newest record''s: person (named the account), org_only (only the organization), refused (401 '
    'or 403), challenged (a bot challenge), invalid (an answer naming no one), unreachable, no_lookup '
    '(no lookup is made for it).';
COMMENT ON COLUMN credentials.http_status IS
    'The newest lookup''s HTTP error status (0 or NULL for none).';
COMMENT ON COLUMN credentials.attempts IS
    'Failed lookups in a row, the newest included (0 after a success).';
COMMENT ON COLUMN credentials.last_attempt_ns IS
    'The newest record''s time (Unix ns).';
COMMENT ON COLUMN credentials.next_attempt_ns IS
    'When it''s looked up again, on its next call (Unix ns).';
COMMENT ON COLUMN credentials.service_account IS
    'A key that belongs to a service, not a person (an OpenAI service-account key): never looked up.';

COMMENT ON COLUMN credential_lookups.key_hash IS
    'The credential (credentials.key_hash).';
COMMENT ON COLUMN credential_lookups.ns IS
    'The record''s time (Unix ns).';
COMMENT ON COLUMN credential_lookups.outcome IS
    'Its outcome (as credentials.outcome).';
COMMENT ON COLUMN credential_lookups.http_status IS
    'Its HTTP error status, if any.';

COMMENT ON COLUMN session_accounts.session_id IS
    'The session (sessions.session_id).';
COMMENT ON COLUMN session_accounts.account_id IS
    'An account its visible model calls named (accounts.account_id, as reported).';
COMMENT ON COLUMN session_accounts.first_ns IS
    'The first such call (Unix ns).';
COMMENT ON COLUMN session_accounts.last_ns IS
    'The last such call (Unix ns).';

COMMENT ON COLUMN session_credentials.session_id IS
    'The session (sessions.session_id).';
COMMENT ON COLUMN session_credentials.key_hash IS
    'A credential its visible model calls carried (credentials.key_hash).';
COMMENT ON COLUMN session_credentials.first_ns IS
    'The first such call (Unix ns).';
COMMENT ON COLUMN session_credentials.last_ns IS
    'The last such call (Unix ns).';

COMMENT ON COLUMN account_devices.account_id IS
    'The account (accounts.account_id).';
COMMENT ON COLUMN account_devices.device_id IS
    'A device its visible model calls came from (calls.device_id).';
COMMENT ON COLUMN account_devices.agent IS
    'The newest call''s agent (calls.source).';
COMMENT ON COLUMN account_devices.agent_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN account_devices.version IS
    'The newest call''s client version.';
COMMENT ON COLUMN account_devices.version_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN account_devices.first_ns IS
    'The first call (Unix ns).';
COMMENT ON COLUMN account_devices.last_ns IS
    'The last call (Unix ns).';

COMMENT ON COLUMN session_edges.child_session_id IS
    'The child session (a Codex thread).';
COMMENT ON COLUMN session_edges.parent_session_id IS
    'Its parent session.';
COMMENT ON COLUMN session_edges.kind IS
    'subagent, review or fork.';
COMMENT ON COLUMN session_edges.first_ns IS
    'The child''s first call that named the parent (Unix ns).';

COMMENT ON COLUMN sessions.session_id IS
    'The session: Claude Code''s session id, a Codex thread id (calls.session_id).';
COMMENT ON COLUMN sessions.start_ns IS
    'Its first visible model call (Unix ns).';
COMMENT ON COLUMN sessions.last_ns IS
    'Its newest visible model call (Unix ns).';
COMMENT ON COLUMN sessions.product IS
    'Its agent, from its first visible model call: claude_code or codex.';
COMMENT ON COLUMN sessions.client IS
    'How the agent was run (calls.client_mode), newest.';
COMMENT ON COLUMN sessions.client_version IS
    'The agent''s version, newest.';
COMMENT ON COLUMN sessions.client_version_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN sessions.hidden_calls IS
    'Its hidden calls (prewarm, title, suggestion).';
COMMENT ON COLUMN sessions.own_title IS
    'Its title: its newest title call''s reply (needs recorded content).';
COMMENT ON COLUMN sessions.origin_kind IS
    'A Codex thread''s origin: subagent, review, fork or resume. NULL for none.';
COMMENT ON COLUMN sessions.origin_session_id IS
    'The session it came from.';
COMMENT ON COLUMN sessions.origin IS
    'The origin as the page shows it: {kind, sessionId, turn, init, agentName}.';
COMMENT ON COLUMN sessions.repo IS
    'A Codex thread''s workspace directory''s name.';
COMMENT ON COLUMN sessions.commit IS
    'That workspace''s latest commit, short.';
COMMENT ON COLUMN sessions.prompts IS
    'Its distinct prompts (turns) on its calls.';
COMMENT ON COLUMN sessions.model_calls IS
    'Its visible model calls.';
COMMENT ON COLUMN sessions.fields_missing IS
    'It has model calls but no account or device on any.';
COMMENT ON COLUMN sessions.person_id IS
    'Its first account (calls.account_id, as reported) on a visible call. NULL with none '
    '(unattributed).';
COMMENT ON COLUMN sessions.device_id IS
    'Its first device on a visible call.';
COMMENT ON COLUMN sessions.networks IS
    'Its distinct caller IPs.';
COMMENT ON COLUMN sessions.effort IS
    'The newest reasoning effort its calls asked for.';
COMMENT ON COLUMN sessions.tokens_input IS
    'Its visible calls'' input tokens, summed.';
COMMENT ON COLUMN sessions.tokens_cache_read IS
    'Their cache-read tokens, summed.';
COMMENT ON COLUMN sessions.tokens_cache_write IS
    'Their cache-write tokens, summed.';
COMMENT ON COLUMN sessions.tokens_output IS
    'Their output tokens, summed.';
COMMENT ON COLUMN sessions.outputs_known IS
    'Its visible calls that report output tokens.';
COMMENT ON COLUMN sessions.tokens_accuracy IS
    'exact (every call reports its output), estimated (some) or missing (none).';
COMMENT ON COLUMN sessions.tool_calls IS
    'Its tool calls.';
COMMENT ON COLUMN sessions.has_facts IS
    'A Codex thread with a workspace or sandbox.';
COMMENT ON COLUMN sessions.facts_cwd IS
    'A Codex thread''s workspace directory.';
COMMENT ON COLUMN sessions.facts_approval IS
    'Not set (always NULL).';
COMMENT ON COLUMN sessions.facts_sandbox IS
    'A Codex thread''s sandbox mode, newest.';
COMMENT ON COLUMN sessions.limits IS
    'A Codex thread''s newest response''s provider headers (calls.provider: its x-codex-* limits).';
COMMENT ON COLUMN sessions.limits_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN sessions.cli_version IS
    'Claude Code''s version from its newest claude-cli user-agent.';
COMMENT ON COLUMN sessions.cli_version_ns IS
    'When that call was (Unix ns).';
COMMENT ON COLUMN sessions.rl_status IS
    'The newest anthropic-ratelimit-unified-status header.';
COMMENT ON COLUMN sessions.rl_util IS
    'Its 7-day utilization (anthropic-ratelimit-unified-7d-utilization).';
COMMENT ON COLUMN sessions.rl_overage IS
    'Its overage status (anthropic-ratelimit-unified-overage-status).';
COMMENT ON COLUMN sessions.rl_ns IS
    'When that response was (Unix ns).';
COMMENT ON COLUMN sessions.unattributed IS
    'It has model calls and no account (indexed by start_ns where true).';
COMMENT ON COLUMN sessions.turns IS
    'Its turns (prompts rows).';
COMMENT ON COLUMN sessions.turns_interrupted IS
    'Those interrupted.';
COMMENT ON COLUMN sessions.active_ns IS
    'Its turns'' times summed, prompt to last step, in ns.';
COMMENT ON COLUMN sessions.work IS
    'Its work, from its w:... keys (TurnWork''s JSON).';
COMMENT ON COLUMN sessions.failed_calls IS
    'Its failed model calls (an error status, or none once ended).';
COMMENT ON COLUMN sessions.recorded IS
    'A call of it kept its content (calls.detail).';
COMMENT ON COLUMN sessions.tools IS
    'Its tool calls by tool name as sent (Bash, mcp__server__tool): name to count.';

COMMENT ON COLUMN account_days.account_id IS
    'The account (accounts.account_id).';
COMMENT ON COLUMN account_days.day_ns IS
    'The UTC day''s start (Unix ns).';
COMMENT ON COLUMN account_days.agent IS
    'claude-code or codex (its sessions'' agent).';
COMMENT ON COLUMN account_days.sessions IS
    'The sessions it appears on that were active that day.';
COMMENT ON COLUMN account_days.session_ids IS
    'Their ids (a window''s distinct sessions are its days'' distinct ids).';
COMMENT ON COLUMN account_days.call_session_ids IS
    'The ids of those with a model call that day.';
COMMENT ON COLUMN account_days.prompts IS
    'Their prompts that day.';
COMMENT ON COLUMN account_days.model_calls IS
    'Their visible model calls that day.';
COMMENT ON COLUMN account_days.outputs_known IS
    'Those that report output tokens.';
COMMENT ON COLUMN account_days.tokens_input IS
    'Their input tokens that day.';
COMMENT ON COLUMN account_days.tokens_cache_read IS
    'Their cache-read tokens that day.';
COMMENT ON COLUMN account_days.tokens_cache_write IS
    'Their cache-write tokens that day.';
COMMENT ON COLUMN account_days.tokens_output IS
    'Their output tokens that day.';
COMMENT ON COLUMN account_days.first_ns IS
    'The day''s first visible call (Unix ns).';
COMMENT ON COLUMN account_days.last_ns IS
    'The day''s last visible call (Unix ns).';
COMMENT ON COLUMN account_days.repos IS
    'Its sessions'' repos.';
COMMENT ON COLUMN account_days.tool_calls IS
    'Their tool calls that day.';
COMMENT ON COLUMN account_days.failed_calls IS
    'Their failed calls that day.';

COMMENT ON COLUMN counted_calls.day_ns IS
    'The UTC day''s start (Unix ns): the day the calls ended in.';
COMMENT ON COLUMN counted_calls.endpoint IS
    'The catalog endpoint''s id.';
COMMENT ON COLUMN counted_calls.key_hash IS
    'The credential (credentials.key_hash).';
COMMENT ON COLUMN counted_calls.raw_key IS
    'The raw file they were in.';
COMMENT ON COLUMN counted_calls.calls IS
    'How many.';
COMMENT ON COLUMN counted_calls.errors IS
    'Those with no status, a status of 400 or more, or an error.';
COMMENT ON COLUMN counted_calls.request_bytes IS
    'Their request bodies'' bytes.';
COMMENT ON COLUMN counted_calls.response_bytes IS
    'Their response bodies'' bytes.';
COMMENT ON COLUMN counted_calls.first_ns IS
    'The first one''s end (Unix ns).';
COMMENT ON COLUMN counted_calls.last_ns IS
    'The last one''s end (Unix ns).';

COMMENT ON COLUMN cred_minutes.minute_ns IS
    'The UTC minute''s start (Unix ns).';
COMMENT ON COLUMN cred_minutes.key_hash IS
    'The credential (credentials.key_hash), '''' for the calls without one.';
COMMENT ON COLUMN cred_minutes.kind IS
    'The calls'' kind (calls.kind).';
COMMENT ON COLUMN cred_minutes.hidden IS
    'Whether they''re hidden calls (calls.hidden_kind set).';
COMMENT ON COLUMN cred_minutes.agent IS
    'Their agent (calls.source, claude_code for a call to Anthropic''s API with none), '''' for none.';
COMMENT ON COLUMN cred_minutes.n IS
    'Calls stored in calls.';
COMMENT ON COLUMN cred_minutes.n_tx IS
    'Those the request log lists as transactions (a WebSocket''s turns, not its connection).';
COMMENT ON COLUMN cred_minutes.agent_call IS
    'Claude Code''s or Codex''s calls (the request log and overview read only these).';
COMMENT ON COLUMN cred_minutes.provider IS
    'The host''s provider: anthropic, openai, google, or '''' for none.';
COMMENT ON COLUMN cred_minutes.inference IS
    'Model calls to a provider among n (calls.inference).';
COMMENT ON COLUMN cred_minutes.first_ns IS
    'The first call (Unix ns).';
COMMENT ON COLUMN cred_minutes.last_ns IS
    'The last call (Unix ns).';
COMMENT ON COLUMN cred_minutes.r_n IS
    'Calls chatter retention deleted (retired_cred): a total is n + r_n.';
COMMENT ON COLUMN cred_minutes.r_n_tx IS
    'Their transactions: a total is n_tx + r_n_tx.';
COMMENT ON COLUMN cred_minutes.r_inference IS
    'Their model calls to a provider: a total is inference + r_inference.';

COMMENT ON COLUMN cred_hours.hour_ns IS
    'The UTC hour''s start (Unix ns).';
COMMENT ON COLUMN cred_hours.key_hash IS
    'The credential (credentials.key_hash), '''' for the calls without one.';
COMMENT ON COLUMN cred_hours.kind IS
    'The calls'' kind (calls.kind).';
COMMENT ON COLUMN cred_hours.hidden IS
    'Whether they''re hidden calls (calls.hidden_kind set).';
COMMENT ON COLUMN cred_hours.agent IS
    'Their agent (calls.source, claude_code for a call to Anthropic''s API with none), '''' for none.';
COMMENT ON COLUMN cred_hours.n IS
    'Calls stored in calls.';
COMMENT ON COLUMN cred_hours.n_tx IS
    'Those the request log lists as transactions (a WebSocket''s turns, not its connection).';
COMMENT ON COLUMN cred_hours.agent_call IS
    'Claude Code''s or Codex''s calls (the request log and overview read only these).';
COMMENT ON COLUMN cred_hours.provider IS
    'The host''s provider: anthropic, openai, google, or '''' for none.';
COMMENT ON COLUMN cred_hours.inference IS
    'Model calls to a provider among n (calls.inference).';
COMMENT ON COLUMN cred_hours.first_ns IS
    'The first call (Unix ns).';
COMMENT ON COLUMN cred_hours.last_ns IS
    'The last call (Unix ns).';
COMMENT ON COLUMN cred_hours.r_n IS
    'Calls chatter retention deleted (retired_cred): a total is n + r_n.';
COMMENT ON COLUMN cred_hours.r_n_tx IS
    'Their transactions: a total is n_tx + r_n_tx.';
COMMENT ON COLUMN cred_hours.r_inference IS
    'Their model calls to a provider: a total is inference + r_inference.';

COMMENT ON COLUMN cred_days.key_hash IS
    'The credential (credentials.key_hash), '''' for the calls without one.';
COMMENT ON COLUMN cred_days.day_ns IS
    'The UTC day''s start (Unix ns).';
COMMENT ON COLUMN cred_days.provider IS
    'The host''s provider: anthropic, openai, google, or '''' for none.';
COMMENT ON COLUMN cred_days.inference IS
    'Its model calls to a provider that day, retired ones included.';
COMMENT ON COLUMN cred_days.calls IS
    'Its calls that day (every call but a probe), retired ones included.';
COMMENT ON COLUMN cred_days.first_ns IS
    'The day''s first call (Unix ns).';
COMMENT ON COLUMN cred_days.last_ns IS
    'The day''s last call (Unix ns).';
