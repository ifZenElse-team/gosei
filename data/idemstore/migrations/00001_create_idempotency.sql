-- +goose Up
-- The answers of the operations declared web.Idempotent, by key: a hash of
-- the operation, the caller and the Idempotency-Key it sent.
CREATE TABLE gosei_idempotency (
    key         text        PRIMARY KEY,
    fingerprint text        NOT NULL,
    status      int         NOT NULL,
    header      jsonb       NOT NULL,
    body        bytea       NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL
);
CREATE INDEX gosei_idempotency_expires ON gosei_idempotency (expires_at);

-- +goose Down
DROP TABLE gosei_idempotency;
