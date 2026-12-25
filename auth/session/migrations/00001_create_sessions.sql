-- +goose Up
-- The sessions of the signed-in users. Only the SHA-256 of the ID of a
-- session is stored, so that a copy of the table opens no session;
-- public_id names a session to its user. user_id is the application's ID
-- of the user, whatever its kind.
CREATE TABLE gosei_sessions (
    id_hash         bytea PRIMARY KEY,
    public_id       uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    user_id         text NOT NULL,
    created_at      timestamptz NOT NULL,
    last_seen_at    timestamptz NOT NULL,
    idle_expires_at timestamptz NOT NULL,
    expires_at      timestamptz NOT NULL,
    user_agent      text NOT NULL DEFAULT '',
    ip              text NOT NULL DEFAULT ''
);

CREATE INDEX gosei_sessions_user ON gosei_sessions (user_id);
CREATE INDEX gosei_sessions_expiry ON gosei_sessions (idle_expires_at);

-- +goose Down
DROP TABLE gosei_sessions;
