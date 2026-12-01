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

-- v0.6.2's schema hash (§3.4): past version 1 it goes, so v0.6.2's workers refuse the database.
-- Nothing has read it since v0.6.3.
DROP TABLE schema_version;
