-- +goose Up
-- Chatter retention (docs/PIPELINE.md §5.5): a client's non-inference calls (the channels
-- retention.chatterKinds names) can leave calls before retention.days, and the credential rollups
-- keep counting them, from retired_cred. In place: no reload.

-- The credential cells of the calls chatter retention deleted, per minute: what credCells gave
-- them (every call but a probe) while they were in calls. A credential minute's rollup row is its
-- calls' cells plus these (cred_minutes r_n, r_n_tx, r_inference). Emptied by every reload, which
-- brings the calls back from the raw files.
CREATE TABLE retired_cred (
    key_hash text NOT NULL,
    minute_ns bigint NOT NULL,
    kind text NOT NULL,
    hidden boolean NOT NULL,
    agent text NOT NULL,
    agent_call boolean NOT NULL,
    provider text NOT NULL,
    n bigint NOT NULL,
    n_tx bigint NOT NULL,
    inference bigint NOT NULL,
    first_ns bigint NOT NULL,
    last_ns bigint NOT NULL,
    PRIMARY KEY (key_hash, minute_ns, kind, hidden, agent, agent_call, provider)
);
-- Retention's trim, and /status's first time.
CREATE INDEX ON retired_cred (minute_ns);

-- Chatter retention reads a channel's calls before its cut, and only those.
CREATE INDEX ON calls (kind, start_ns);

-- Nothing looks a call up by request_id or client_request_id; message_id and parent_message_id are
-- looked up by value (the drawer's previous and next), so their NULLs (most calls) needn't be
-- indexed. The builds come first and the drops last: a build blocks only writes (the workers, which
-- are migrating), and a drop's exclusive lock, which blocks the API's reads, is then held only until
-- the commit. The new indexes take temporary names until the old ones are gone.
CREATE INDEX calls_message_id_set_idx ON calls (message_id) WHERE message_id IS NOT NULL;
CREATE INDEX calls_parent_message_id_set_idx ON calls (parent_message_id) WHERE parent_message_id IS NOT NULL;

-- n, n_tx and inference stay the calls still stored (the request log pages through them); the r_
-- columns are the retired ones'. A total is both. Like the drops below, these take an exclusive
-- lock held to the commit, so they come after the builds.
ALTER TABLE cred_minutes
    ADD COLUMN r_n bigint NOT NULL DEFAULT 0,
    ADD COLUMN r_n_tx bigint NOT NULL DEFAULT 0,
    ADD COLUMN r_inference bigint NOT NULL DEFAULT 0;
ALTER TABLE cred_hours
    ADD COLUMN r_n bigint NOT NULL DEFAULT 0,
    ADD COLUMN r_n_tx bigint NOT NULL DEFAULT 0,
    ADD COLUMN r_inference bigint NOT NULL DEFAULT 0;

DROP INDEX calls_request_id_idx;
DROP INDEX calls_client_request_id_idx;
DROP INDEX calls_message_id_idx;
DROP INDEX calls_parent_message_id_idx;
ALTER INDEX calls_message_id_set_idx RENAME TO calls_message_id_idx;
ALTER INDEX calls_parent_message_id_set_idx RENAME TO calls_parent_message_id_idx;
