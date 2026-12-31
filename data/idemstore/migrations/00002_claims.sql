-- +goose Up
-- A key is claimed before its request runs: a row without an answer
-- (status is null) whose owner is the run, until leased_until unless the
-- run renews it. applied_at is set in the transaction of what the request
-- writes. Instances of the version before read a claim as an answer they
-- cannot decode and fail the repeat, rather than run it twice.
ALTER TABLE gosei_idempotency
    ALTER COLUMN status DROP NOT NULL,
    ALTER COLUMN header DROP NOT NULL,
    ALTER COLUMN body   DROP NOT NULL,
    ADD COLUMN owner        text,
    ADD COLUMN leased_until timestamptz,
    ADD COLUMN applied_at   timestamptz;

-- +goose Down
DELETE FROM gosei_idempotency WHERE status IS NULL;
ALTER TABLE gosei_idempotency
    DROP COLUMN owner,
    DROP COLUMN leased_until,
    DROP COLUMN applied_at,
    ALTER COLUMN status SET NOT NULL,
    ALTER COLUMN header SET NOT NULL,
    ALTER COLUMN body   SET NOT NULL;
