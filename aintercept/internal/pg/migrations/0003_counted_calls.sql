-- +goose Up
-- Counted endpoints (events/endpoints.json, status "counted"; docs/PIPELINE.md §3.5): calls that are
-- only counted, never stored as calls rows. In place: no reload.

-- One raw file's count of a counted endpoint's calls by credential and UTC day (day_ns: its start,
-- as cred_days). Keyed by the file, so loading it again writes the same totals (§2.2: every write
-- is a keyed upsert); a credential's day is the sum of its rows.
CREATE TABLE counted_calls (
    day_ns bigint NOT NULL,
    endpoint text NOT NULL,
    key_hash text NOT NULL,
    raw_key text NOT NULL,
    calls bigint NOT NULL,
    errors bigint NOT NULL,
    request_bytes bigint NOT NULL,
    response_bytes bigint NOT NULL,
    first_ns bigint NOT NULL,
    last_ns bigint NOT NULL,
    PRIMARY KEY (day_ns, endpoint, key_hash, raw_key)
);
-- A credential's counted calls by day.
CREATE INDEX ON counted_calls (key_hash, day_ns);
