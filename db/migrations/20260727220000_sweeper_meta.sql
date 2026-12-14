-- +micrate Up

-- Tiny key/value store for sweeper operational state (last sweep, last
-- backup), surfaced on the dashboard /health page. Timestamps as values;
-- the sweeper upserts after every pass.
CREATE TABLE sweeper_meta (
  key   text PRIMARY KEY,
  value timestamptz NOT NULL
);

-- +micrate Down
DROP TABLE sweeper_meta;
