-- +goose Up
-- One row per published event that has subscribers.
CREATE TABLE gosei_outbox_events (
    id           uuid PRIMARY KEY,
    name         text NOT NULL,
    payload      jsonb NOT NULL,
    request_id   text NOT NULL DEFAULT '',
    trace_id     text NOT NULL DEFAULT '',
    user_id      text NOT NULL DEFAULT '',
    published_at timestamptz NOT NULL DEFAULT now()
);

-- One row per event and subscriber, written with the event: each subscriber
-- has its own state, attempts and error.
CREATE TABLE gosei_outbox_deliveries (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id        uuid NOT NULL REFERENCES gosei_outbox_events (id) ON DELETE CASCADE,
    subscriber      text NOT NULL,
    state           text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'delivered', 'failed')),
    attempts        integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    delivered_at    timestamptz,
    UNIQUE (event_id, subscriber)
);

-- What the relay claims: the pending deliveries in publication order.
CREATE INDEX gosei_outbox_deliveries_pending ON gosei_outbox_deliveries (id) WHERE state = 'pending';
-- What the retention deletes.
CREATE INDEX gosei_outbox_deliveries_delivered ON gosei_outbox_deliveries (delivered_at) WHERE state = 'delivered';

-- +goose Down
DROP TABLE gosei_outbox_deliveries;
DROP TABLE gosei_outbox_events;
