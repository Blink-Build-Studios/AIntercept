-- +goose Up
-- trace_call and envoy_log (#170): a call's Envoy id, which its access-log line in the object store
-- (<prefix>/envoy-log/) carries too, and its trail, the phases the observer saw. Both from the
-- call's records; calls stored before 0013 have neither. In place: no reload.
ALTER TABLE calls
    ADD COLUMN envoy_id text,
    ADD COLUMN trail text;

COMMENT ON COLUMN calls.envoy_id IS
    'The id Envoy generated for the request (a random UUID in Envoy''s filter state, never a header, '
    'so it never reaches the provider). Its access-log line (MCP envoy_log, under envoy-log/ in the '
    'object store) carries the same id: the join between Envoy''s view and this row. A WebSocket''s '
    'turns share their connection''s. NULL for calls from before migration 0013, or through an Envoy '
    'config without the id. Not indexed: envoy_log resolves a line''s call within its time window.';
COMMENT ON COLUMN calls.trail IS
    'The phases the observer saw for the call (docs/PIPELINE.md §2.1, "The trail"): one token per '
    'phase, ms since its first row: H request headers, B request body (chunks/bytes), h response '
    'headers (status), b response body, T WebSocket turns, C complete, D disconnect, W WebSocket '
    'closed; ! marks end of stream. E.g. H@0 B2/4120!@12-40 h200@812 b57/80211!@815-5200 C@5210. '
    'The start''s (up to the request''s end) while the call is open, the end''s once it ends. Never a '
    'body or a header value. MCP trace_call decodes it.';
