-- +goose Up
-- Attribution (handoff §11U; docs/PIPELINE.md §3.1, §3.3, §5.2): who is behind each model call.
-- In place: no reload. Calls ingested before it count as not inference (no backfill).

-- Whether a call is a model call to a provider (canon.IsInference), written by ingest.
ALTER TABLE calls ADD COLUMN inference boolean NOT NULL DEFAULT false;

-- v0.6.2's schema hash (§3.4): past version 1 it goes, so v0.6.2's workers refuse the database.
-- Nothing has read it since v0.6.3.
DROP TABLE schema_version;
