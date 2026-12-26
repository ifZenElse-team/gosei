-- +goose Up
-- The outbox no longer exchanges events with other services: what came from
-- a broker is not kept apart any more.
DROP TABLE gosei_outbox_rejected;
ALTER TABLE gosei_outbox_events DROP COLUMN source;

-- +goose Down
ALTER TABLE gosei_outbox_events ADD COLUMN source text NOT NULL DEFAULT '';
CREATE TABLE gosei_outbox_rejected (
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
