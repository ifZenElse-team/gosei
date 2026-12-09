-- +goose Up
-- The application that published an event received from a broker; empty
-- for an event of this application.
ALTER TABLE gosei_outbox_events ADD COLUMN source text NOT NULL DEFAULT '';

-- Messages received from a broker that could not be stored as an event:
-- not an envelope, an event no module subscribes to. Kept, with the reason,
-- for "events status", until somebody deletes them.
CREATE TABLE gosei_outbox_rejected (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject     text NOT NULL,
    event       text NOT NULL DEFAULT '',
    event_id    text NOT NULL DEFAULT '',
    source      text NOT NULL DEFAULT '',
    data        bytea NOT NULL,
    -- SHA-256 of the subject and the data: a message delivered again is
    -- kept once.
    digest      bytea NOT NULL UNIQUE,
    error       text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE gosei_outbox_rejected;
ALTER TABLE gosei_outbox_events DROP COLUMN source;
