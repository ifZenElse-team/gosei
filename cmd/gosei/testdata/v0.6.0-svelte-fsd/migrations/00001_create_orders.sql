-- +goose Up
-- The table of the module orders, as gosei gen module made it. Until this
-- migration has been applied anywhere but your own development database,
-- shape the table here instead of adding a migration that reshapes it:
-- edit this file, then "gosei db reset --yes" (it deletes the development
-- database with its data) and "gosei dev" apply it again. Once it is
-- applied anywhere shared — a branch others run, staging, production —
-- never edit it: add a migration (gosei gen migration).
CREATE TABLE orders (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- Set when the row is deleted: a deleted row is kept, and every query
    -- of the module leaves it out (WHERE deleted_at IS NULL).
    deleted_at timestamptz
);

-- The list of the live rows, newest first.
CREATE INDEX orders_live ON orders (created_at DESC, id DESC) WHERE deleted_at IS NULL;

-- +goose Down
DROP TABLE orders;
