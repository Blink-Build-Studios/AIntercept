-- +goose Up
-- Attribution (handoff §11U; docs/PIPELINE.md §3.1, §3.3, §5.2): who is behind each model call.
-- In place: no reload. Calls ingested before it count as not inference (no backfill).

-- Whether a call is a model call to a provider (canon.IsInference), written by ingest.
ALTER TABLE calls ADD COLUMN inference boolean NOT NULL DEFAULT false;

-- Every lookup's outcome, not only an owner (§3.3): a credential's row can name no account (a
-- failure, an organization alone, no lookup), and keeps the newest attempt's status beside the
-- newest owner. Its sessions by credential, for /people/unattributed?credential= and /attribution.
ALTER TABLE credentials ALTER COLUMN account_id DROP NOT NULL, ALTER COLUMN source DROP NOT NULL,
    ALTER COLUMN verified_ns DROP NOT NULL,
    ADD COLUMN provider text, ADD COLUMN credential_type text, ADD COLUMN host text, ADD COLUMN client text,
    ADD COLUMN org_id text, ADD COLUMN org_name text, ADD COLUMN outcome text, ADD COLUMN http_status bigint,
    ADD COLUMN attempts bigint, ADD COLUMN last_attempt_ns bigint, ADD COLUMN next_attempt_ns bigint;
CREATE INDEX ON session_credentials (key_hash, last_ns);

-- The credential rollups count every call but a probe, the coding agents' apart (agent_call: what
-- the overview and the request log read), by provider, with the model calls to a provider and the
-- first and last. A row from before is a coding agent's, with no provider or model calls: it's
-- recomputed when its minute next gets a call. cred_days sums a credential's hours per UTC day.
ALTER TABLE cred_minutes ADD COLUMN agent_call boolean NOT NULL DEFAULT true, ADD COLUMN provider text NOT NULL DEFAULT '',
    ADD COLUMN inference bigint NOT NULL DEFAULT 0, ADD COLUMN first_ns bigint, ADD COLUMN last_ns bigint;
ALTER TABLE cred_minutes DROP CONSTRAINT cred_minutes_pkey, ADD PRIMARY KEY (key_hash, minute_ns, kind, hidden, agent, agent_call, provider);
ALTER TABLE cred_hours ADD COLUMN agent_call boolean NOT NULL DEFAULT true, ADD COLUMN provider text NOT NULL DEFAULT '',
    ADD COLUMN inference bigint NOT NULL DEFAULT 0, ADD COLUMN first_ns bigint, ADD COLUMN last_ns bigint;
ALTER TABLE cred_hours DROP CONSTRAINT cred_hours_pkey, ADD PRIMARY KEY (key_hash, hour_ns, kind, hidden, agent, agent_call, provider);
CREATE TABLE cred_days (
    key_hash text NOT NULL,
    day_ns bigint NOT NULL,
    provider text NOT NULL,
    inference bigint NOT NULL,
    calls bigint NOT NULL,
    first_ns bigint NOT NULL,
    last_ns bigint NOT NULL,
    PRIMARY KEY (key_hash, day_ns, provider)
);
CREATE INDEX ON cred_days (day_ns);

-- v0.6.2's schema hash (§3.4): past version 1 it goes, so v0.6.2's workers refuse the database.
-- Nothing has read it since v0.6.3.
DROP TABLE schema_version;
