-- +goose Up
-- Ingest against untrusted request fields (docs/PIPELINE.md §2.2, §5.5). In place: no reload.

-- A raw file's attempts. Each claim counts one, in its own transaction before the file is read, so
-- an attempt that never finishes (its worker killed) still counts; a file that fails MaxAttempts
-- times is quarantined: no worker tries it again, /lag leaves it out, and an operator requeues it.
-- Every file unloaded now starts with no attempts: the files the earlier loaders retried on every
-- pass (one oversized value rolled each back) are requeued, and load with their values capped.
ALTER TABLE ingest_files
    ADD COLUMN attempts integer NOT NULL DEFAULT 0,
    ADD COLUMN retry_at timestamptz,
    ADD COLUMN quarantined_at timestamptz,
    ADD COLUMN last_error text;
COMMENT ON TABLE ingest_files IS
    'Bookkeeping: the raw files ingest listed, when a worker loaded each, and its attempts. loaded_at '
    'NULL and quarantined_at NULL is still to load (indexed); quarantined_at set is given up on after '
    'its attempts, until an operator requeues it (last_error says why).';
COMMENT ON COLUMN ingest_files.attempts IS
    'Times a worker has claimed the file to load it, each counted before it read the file; one that '
    'failed for a reason not the file''s own (an outage, a stop) is given back.';
COMMENT ON COLUMN ingest_files.retry_at IS
    'No worker claims the file before this: a live attempt''s lease, or the wait after a failed one.';
COMMENT ON COLUMN ingest_files.quarantined_at IS
    'When the file was quarantined after its attempts: never tried again until an operator requeues '
    'it (NULL: not quarantined).';
COMMENT ON COLUMN ingest_files.last_error IS
    'Why the file''s last failed attempt failed (its first 512 bytes); NULL if none has.';

-- What a worker claims from, in key order, and /lag: the files to load, not the quarantined ones.
-- The quarantined, for /metrics (retention keeps them for an operator).
DROP INDEX ingest_files_key_idx;
CREATE INDEX ingest_files_key_idx ON ingest_files (key) WHERE loaded_at IS NULL AND quarantined_at IS NULL;
CREATE INDEX ON ingest_files (quarantined_at) WHERE quarantined_at IS NOT NULL;

-- A tool list's newest call (its start, else its end; moved forward at most hourly), so retention
-- deletes the lists no retained call carries by this index alone. The lists from before start at
-- this migration's time: they go one window after it, by when every call that carried them has.
ALTER TABLE tool_lists ADD COLUMN last_ns bigint NOT NULL DEFAULT (extract(epoch FROM now()) * 1e9)::bigint;
ALTER TABLE tool_lists ALTER COLUMN last_ns DROP DEFAULT;
COMMENT ON TABLE tool_lists IS
    'Facts: each tool list a request carried, once: its tools'' names, sorted and distinct (at most '
    '1,000 names of 128 bytes, 64 KiB in all), by the hash calls.tools_list names it by. Retention '
    'deletes a list once no retained call carries it (last_ns, indexed).';
COMMENT ON COLUMN tool_lists.last_ns IS
    'The newest call that carried the list (its start, else its end; Unix ns), moved forward at most '
    'once an hour: retention deletes the list once this is an hour before its cut.';
CREATE INDEX ON tool_lists (last_ns);
