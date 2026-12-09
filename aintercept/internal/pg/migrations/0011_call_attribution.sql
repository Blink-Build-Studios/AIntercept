-- +goose Up
-- A call's account is its credential's verified owner when a lookup has named one (#166), not the
-- account the client reports: calls.account_id is the attributed account (what People, the
-- rollups and MCP read), reported_account_id what the client sent, account_verified which it is.
-- In place: no reload.
ALTER TABLE calls
    ADD COLUMN reported_account_id text,
    ADD COLUMN account_verified boolean NOT NULL DEFAULT false;

-- The stored calls' account_id is what they reported: kept as reported. Each is verified when its
-- credential's owner is that account. None is moved: a call whose owner disagrees stays on its
-- reported account (no backfill; a newer lookup of its credential moves it, as any).
UPDATE calls c SET reported_account_id = c.account_id,
    account_verified = coalesce(c.account_id = (SELECT cr.account_id FROM credentials cr WHERE cr.key_hash = c.key_hash), false)
WHERE c.account_id IS NOT NULL;

-- When a lookup moves a credential's calls to another account, the account they leave keeps a
-- device only while another of its visible calls still came from it: found by this index.
CREATE INDEX ON calls (account_id, device_id) WHERE hidden_kind IS NULL AND device_id IS NOT NULL;

COMMENT ON COLUMN calls.account_id IS
    'The account the call is attributed to: its credential''s verified owner (credentials.account_id '
    'by key_hash) when a lookup has named one, else the account the client reported '
    '(reported_account_id). account_verified says which. What People, session_accounts and the '
    'account rollups read.';
COMMENT ON COLUMN calls.reported_account_id IS
    'The account the client reported (Claude Code''s metadata.user_id, Codex''s chatgpt-account-id '
    'header), unchecked. Kept when it disagrees with the verified owner, never attributed: those '
    'calls are reported_account_id <> account_id. NULL when it reported none.';
COMMENT ON COLUMN calls.account_verified IS
    'Whether account_id is the credential''s verified owner (true) or the client''s report, because '
    'no lookup has named the credential''s account (false: lookups off, an org-only key, a lookup '
    'pending or failed). Calls stored before migration 0011 are true only where the two agreed.';
COMMENT ON COLUMN credentials.account_id IS
    'The verified owner''s account (accounts.account_id), from the newest record that named one. NULL '
    'until one does. The credential''s calls are attributed to it (calls.account_id).';
COMMENT ON TABLE credentials IS
    'Facts: one row per credential (by key_hash, never the credential), from every lookup''s record: '
    'its verified owner (account_id, org_id, org_name, source, verified_ns: NULL until a lookup or an '
    'observed account response names one, never erased by a failure) and its newest record''s status '
    '(outcome, http_status, attempts, times, type, provider, host, client). Many credentials to one '
    'account. A call is attributed to its credential''s account_id (calls.account_id). Indexed by '
    'account_id.';
COMMENT ON TABLE session_accounts IS
    'Facts: the accounts each session''s visible model calls are attributed to (calls.account_id), '
    'with the first and last call''s time. Indexed by (account_id, first_ns): an account''s sessions.';
COMMENT ON COLUMN session_accounts.account_id IS
    'An account its visible model calls are attributed to (accounts.account_id).';
COMMENT ON COLUMN sessions.person_id IS
    'Its first account (calls.account_id, attributed) on a visible call. NULL with none '
    '(unattributed).';
