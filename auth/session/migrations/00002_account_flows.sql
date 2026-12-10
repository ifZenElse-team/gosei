-- +goose Up
-- The account flows: the display name of a user, the accounts of an open
-- sign-up waiting for their address to be verified, and invitations.
-- Instances of the previous version keep working while this one rolls
-- out: they read the columns they name and insert users with the defaults
-- below — a name of none, an account that is not pending.
ALTER TABLE gosei_auth_users ADD COLUMN name text NOT NULL DEFAULT '';
-- An account of an open sign-up whose address is not verified yet: it
-- cannot sign in, and it is removed when its verification link expires.
ALTER TABLE gosei_auth_users ADD COLUMN pending boolean NOT NULL DEFAULT false;

-- Invitations: an administrator invites an address with roles; the person
-- who follows the link sets a password and becomes a user. Only the
-- SHA-256 of the token of the link is stored. One live invitation per
-- address: inviting it again replaces it, and the old link dies.
CREATE TABLE gosei_auth_invitations (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email      text NOT NULL,
    name       text NOT NULL DEFAULT '',
    roles      text[] NOT NULL DEFAULT '{}',
    invited_by uuid REFERENCES gosei_auth_users (id) ON DELETE SET NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE UNIQUE INDEX gosei_auth_invitations_email ON gosei_auth_invitations (lower(email));
CREATE INDEX gosei_auth_tokens_user ON gosei_auth_tokens (user_id, purpose);

-- +goose Down
DROP INDEX gosei_auth_tokens_user;
DROP TABLE gosei_auth_invitations;
ALTER TABLE gosei_auth_users DROP COLUMN pending;
ALTER TABLE gosei_auth_users DROP COLUMN name;
