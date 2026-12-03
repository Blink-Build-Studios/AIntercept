-- +goose Up
-- Override mode (docs/OVERRIDE.md, #140): a call that came through an alias host keeps its upstream
-- as host, with the alias and the org gate's verdict beside it. In place: no reload; calls from
-- before, and transparent calls, have neither.
ALTER TABLE calls ADD COLUMN alias text, ADD COLUMN org_check text;
