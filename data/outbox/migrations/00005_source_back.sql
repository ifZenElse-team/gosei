-- +goose Up
-- What the previous migration dropped is given back, for the instances of
-- gosei v0.8.0 that run beside a newer one or are started again after it:
-- their relay reads the column, and their "events status" the table, with or
-- without a broker. Nothing of this version reads or writes either.
--
-- Dropped for good in the release after the one that ships this file, by a
-- new migration, with IF EXISTS (AGENTS.md, the outbox).
ALTER TABLE gosei_outbox_events ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS gosei_outbox_rejected (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject     text NOT NULL,
    event       text NOT NULL DEFAULT '',
    event_id    text NOT NULL DEFAULT '',
    source      text NOT NULL DEFAULT '',
    data        bytea NOT NULL,
    digest      bytea NOT NULL UNIQUE,
    error       text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
-- To the schema the previous migration left: its Down adds both again.
DROP TABLE IF EXISTS gosei_outbox_rejected;
ALTER TABLE gosei_outbox_events DROP COLUMN IF EXISTS source;
