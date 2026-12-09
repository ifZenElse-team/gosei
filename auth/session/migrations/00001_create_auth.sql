-- +goose Up
-- The users of the application's own accounts. Applications refer to a
-- user by id (a foreign key to gosei_auth_users (id) is allowed); the rest
-- of the table is the framework's.
CREATE TABLE gosei_auth_users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL,
    password_hash text NOT NULL,
    roles         text[] NOT NULL DEFAULT '{}',
    disabled_at   timestamptz,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    deleted_at    timestamptz
);

-- One account per e-mail address among the live ones, compared without case.
CREATE UNIQUE INDEX gosei_auth_users_email ON gosei_auth_users (lower(email)) WHERE deleted_at IS NULL;

-- The sessions: only the SHA-256 of the session ID is stored, so that a
-- copy of the table opens no session. public_id names a session to its
-- user (the list of sessions, revoking one).
CREATE TABLE gosei_auth_sessions (
    id_hash         bytea PRIMARY KEY,
    public_id       uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    user_id         uuid NOT NULL REFERENCES gosei_auth_users (id) ON DELETE CASCADE,
    created_at      timestamptz NOT NULL,
    last_seen_at    timestamptz NOT NULL,
    idle_expires_at timestamptz NOT NULL,
    expires_at      timestamptz NOT NULL,
    user_agent      text NOT NULL DEFAULT '',
    ip              text NOT NULL DEFAULT ''
);

CREATE INDEX gosei_auth_sessions_user ON gosei_auth_sessions (user_id);
CREATE INDEX gosei_auth_sessions_expiry ON gosei_auth_sessions (expires_at);

-- Failed sign-ins, per account (key "account:<e-mail>") and per source
-- address ("ip:<address>"), shared by every instance of the application.
CREATE TABLE gosei_auth_attempts (
    key          text PRIMARY KEY,
    failures     integer NOT NULL,
    window_start timestamptz NOT NULL,
    locked_until timestamptz
);

-- Single-use tokens of the flows an application builds (password reset,
-- e-mail verification, invitations): only the SHA-256 is stored.
CREATE TABLE gosei_auth_tokens (
    hash       bytea PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES gosei_auth_users (id) ON DELETE CASCADE,
    purpose    text NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz
);

CREATE INDEX gosei_auth_tokens_expiry ON gosei_auth_tokens (expires_at);

-- +goose Down
DROP TABLE gosei_auth_tokens;
DROP TABLE gosei_auth_attempts;
DROP TABLE gosei_auth_sessions;
DROP TABLE gosei_auth_users;
