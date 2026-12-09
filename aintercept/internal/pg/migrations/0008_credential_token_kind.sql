-- +goose Up
-- A credential's token kind (issue #159): its leading non-secret segments, such as sk-ant-admin01,
-- so an operator can see what an `other` credential is. In place: no reload. NULL on rows from
-- before, until the credential's next record.
ALTER TABLE credentials ADD COLUMN token_kind text;
COMMENT ON COLUMN credentials.token_kind IS
    'The token''s type marker: its leading non-secret segments (sk-ant-oat01, sk-ant-admin01, sk-proj, '
    'jwt; other for a token of no known shape). Says what kind an `other` credential is. The greatest '
    'recorded; NULL until a record names it.';
