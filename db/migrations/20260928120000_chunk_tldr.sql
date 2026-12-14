-- +micrate Up

-- Optional reader-only bullets; never part of the rendered markdown body.
ALTER TABLE chunks ADD COLUMN tldr text[] NOT NULL DEFAULT '{}';

-- +micrate Down

ALTER TABLE chunks DROP COLUMN IF EXISTS tldr;
