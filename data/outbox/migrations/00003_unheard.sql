-- +goose Up
-- Events published while no module subscribed to them and not relayed to a
-- broker: nothing is stored to deliver, only that it happened, for "events
-- status". Removed after the retention, like delivered events.
CREATE TABLE gosei_outbox_unheard (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name         text NOT NULL,
    published_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gosei_outbox_unheard_published_at ON gosei_outbox_unheard (published_at);

-- +goose Down
DROP TABLE gosei_outbox_unheard;
