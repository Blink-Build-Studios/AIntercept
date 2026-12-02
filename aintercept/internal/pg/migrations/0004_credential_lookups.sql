-- +goose Up
-- Attribution follow-ups (handoff §11V; docs/PIPELINE.md §3.3). In place: no reload.

-- A key that belongs to a service, not a person (an OpenAI service-account key): a status value, the
-- newest record's. NULL on rows from before: not one.
ALTER TABLE credentials ADD COLUMN service_account boolean;

-- Every credential record, as the credential's lookup log (the credential drawer's latest lookups):
-- when, its outcome and status. Written by ingest, once per record; retention by its time.
CREATE TABLE credential_lookups (
    key_hash text NOT NULL,
    ns bigint NOT NULL,
    outcome text NOT NULL,
    http_status bigint,
    PRIMARY KEY (key_hash, ns, outcome)
);
