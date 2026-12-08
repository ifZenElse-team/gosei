-- +goose Up
-- One row per job, from the moment it is enqueued until the retention
-- deletes it after it finished.
CREATE TABLE gosei_jobs (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text NOT NULL,
    payload      jsonb NOT NULL,
    state        text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'done', 'failed', 'cancelled')),
    attempts     integer NOT NULL DEFAULT 0,
    -- When the job is due (pending) or its lease runs out (running).
    run_at       timestamptz NOT NULL,
    -- When it was first due: the time given at enqueue, or a tick.
    scheduled_at timestamptz NOT NULL,
    enqueued_at  timestamptz NOT NULL,
    finished_at  timestamptz,
    unique_key   text,
    group_key    text,
    request_id   text NOT NULL DEFAULT '',
    trace_id     text NOT NULL DEFAULT '',
    user_id      text NOT NULL DEFAULT '',
    last_error   text
);

-- What the queue claims: pending jobs that are due and running ones whose
-- lease ran out, oldest first.
CREATE INDEX gosei_jobs_due ON gosei_jobs (run_at, id) WHERE state IN ('pending', 'running');
-- What a concurrency limit counts.
CREATE INDEX gosei_jobs_running ON gosei_jobs (kind) WHERE state = 'running';
-- A uniqueness key holds per kind, as long as the row exists.
CREATE UNIQUE INDEX gosei_jobs_unique ON gosei_jobs (kind, unique_key) WHERE unique_key IS NOT NULL;
-- The progress of a group.
CREATE INDEX gosei_jobs_group ON gosei_jobs (group_key, state) WHERE group_key IS NOT NULL;
-- What the retention deletes.
CREATE INDEX gosei_jobs_finished ON gosei_jobs (finished_at) WHERE state IN ('done', 'cancelled');

-- One row per kind with a rate or concurrency limit: claiming jobs of the
-- kind locks it, so that the instances apply the limit one at a time.
-- starts holds the start times that a rate limit still counts.
CREATE TABLE gosei_jobs_limits (
    kind   text PRIMARY KEY,
    starts timestamptz[] NOT NULL DEFAULT '{}'
);

-- One row per schedule: the next tick not yet enqueued. The instance that
-- moves it on enqueues the tick.
CREATE TABLE gosei_jobs_schedules (
    name      text PRIMARY KEY,
    spec      text NOT NULL,
    zone      text NOT NULL,
    next_tick timestamptz NOT NULL,
    last_tick timestamptz
);

-- +goose Down
DROP TABLE gosei_jobs_schedules;
DROP TABLE gosei_jobs_limits;
DROP TABLE gosei_jobs;
