-- +goose Up
-- A group of jobs gets its row when it is first enqueued into or steered:
-- whether its waiting jobs may start (state), and whether its producer
-- has enqueued all of them (sealed_at). seal_token marks the transaction
-- that sealed it, which handles the end of the group if it is done at
-- once. The claim of a job locks the row of its group (FOR SHARE), so that
-- a pause or a cancellation, which updates it, waits for the claims under
-- way and none follows it.
-- A worker of the previous version ignores the state: during a rolling
-- deploy it may still start jobs of a paused group.
ALTER TABLE gosei_jobs_groups
    ADD COLUMN state      text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'paused', 'cancelled')),
    ADD COLUMN sealed_at  timestamptz,
    ADD COLUMN seal_token uuid,
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

-- The groups whose waiting jobs are being cancelled in the background.
CREATE INDEX gosei_jobs_groups_cancelled ON gosei_jobs_groups (group_key) WHERE state = 'cancelled';

-- A schedule made at run time (jobs.Scheduler) keeps its job in its row;
-- a schedule of the code has it in the code. Workers of the previous
-- version read only the rows of the schedules of their code.
ALTER TABLE gosei_jobs_schedules
    ADD COLUMN dynamic boolean NOT NULL DEFAULT false,
    ADD COLUMN kind    text,
    ADD COLUMN payload jsonb,
    ADD CONSTRAINT gosei_jobs_schedules_dynamic_job CHECK (NOT dynamic OR (kind IS NOT NULL AND payload IS NOT NULL));

-- What the scheduler reads: the dynamic schedules due first.
CREATE INDEX gosei_jobs_schedules_due ON gosei_jobs_schedules (next_tick) WHERE dynamic;

-- +goose Down
DROP INDEX gosei_jobs_schedules_due;
ALTER TABLE gosei_jobs_schedules
    DROP CONSTRAINT gosei_jobs_schedules_dynamic_job,
    DROP COLUMN payload,
    DROP COLUMN kind,
    DROP COLUMN dynamic;
DROP INDEX gosei_jobs_groups_cancelled;
ALTER TABLE gosei_jobs_groups
    DROP COLUMN created_at,
    DROP COLUMN seal_token,
    DROP COLUMN sealed_at,
    DROP COLUMN state;
