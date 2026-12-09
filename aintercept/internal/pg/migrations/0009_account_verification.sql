-- +goose Up
-- Unverified JWT claims can't take over a person (#155 item 5). An account's email, name and org
-- are ranked: a lookup's value outranks every reported one (a JWT's claims, an account response),
-- then the newest wins. verified_ns is when a provider last named the account as a credential's
-- owner; People links and names people only by the accounts that have one. In place: no reload.
ALTER TABLE accounts
    ADD COLUMN email_verified boolean NOT NULL DEFAULT false,
    ADD COLUMN name_verified boolean NOT NULL DEFAULT false,
    ADD COLUMN org_verified boolean NOT NULL DEFAULT false,
    ADD COLUMN verified_ns bigint;

-- The accounts a provider has named, from the credentials it named them for (each credential's
-- newest owner). The values already stored stay reported until the account's next lookup outranks
-- them; an account that only claims name keeps its row, and People leaves it out of every pick.
UPDATE accounts a SET verified_ns = c.verified_ns
FROM (SELECT account_id, max(verified_ns) AS verified_ns FROM credentials
      WHERE account_id <> '' AND verified_ns IS NOT NULL GROUP BY account_id) c
WHERE c.account_id = a.account_id;

COMMENT ON TABLE accounts IS
    'Facts: one row per account a sighting named (a client''s account response such as Claude Code''s '
    '/api/oauth/profile, a JWT''s claims, or a credential lookup). email, name and org are ranked: a '
    'lookup''s value outranks every reported one, then the newest wins (codex_plan: the newest). A '
    'person is an email group: the accounts sharing lower(email) (indexed), of those a provider has '
    'named (verified_ns set). An account only claims name links to no one and names no one.';
COMMENT ON COLUMN accounts.email IS
    'The email of the newest lookup that named one, else of the newest sighting (email_verified says '
    'which).';
COMMENT ON COLUMN accounts.email_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.name IS
    'The name of the newest lookup that named one, else of the newest sighting (name_verified says '
    'which).';
COMMENT ON COLUMN accounts.name_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.org IS
    'The organization of the newest lookup that named one, else of the newest sighting (org_verified '
    'says which).';
COMMENT ON COLUMN accounts.org_ns IS
    'When that sighting was (Unix ns).';
COMMENT ON COLUMN accounts.email_verified IS
    'Whether email came from a provider''s lookup of the caller''s credential (true) or from the '
    'traffic''s report: a JWT''s claims, which nothing checks, or an account response (false).';
COMMENT ON COLUMN accounts.name_verified IS
    'Whether name came from a provider''s lookup of the caller''s credential (true) or from the '
    'traffic''s report (false).';
COMMENT ON COLUMN accounts.org_verified IS
    'Whether org came from a provider''s lookup of the caller''s credential (true) or from the '
    'traffic''s report (false).';
COMMENT ON COLUMN accounts.verified_ns IS
    'When a provider last named this account as a credential''s owner, by a lookup or its account '
    'response to a call with the credential (Unix ns). NULL: only unverified claims name it, and '
    'People neither links it by email nor shows its name or email.';
