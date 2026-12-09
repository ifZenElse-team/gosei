-- +goose Up
-- The ID of a job that its handler sees (jobs.Info.ID): a UUID, like the
-- ID of an event, unique beyond this database. id stays the order of the
-- queue. A worker of the previous version inserts without it and gets the
-- default.
ALTER TABLE gosei_jobs ADD COLUMN uid uuid NOT NULL DEFAULT gen_random_uuid();
CREATE UNIQUE INDEX gosei_jobs_uid ON gosei_jobs (uid);

-- +goose Down
DROP INDEX gosei_jobs_uid;
ALTER TABLE gosei_jobs DROP COLUMN uid;
