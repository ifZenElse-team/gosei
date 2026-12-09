-- +goose Up
-- One row per group of jobs of which the retention deleted finished jobs:
-- how many were done and cancelled. The progress of a group adds them to
-- the jobs still in gosei_jobs, so that a group that is done keeps saying
-- so. A row is kept until deleted by hand. A worker of the previous version
-- deletes without counting: a group pruned by it during a rolling deploy
-- counts fewer finished jobs.
CREATE TABLE gosei_jobs_groups (
    group_key text PRIMARY KEY,
    done      bigint NOT NULL DEFAULT 0,
    cancelled bigint NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE gosei_jobs_groups;
