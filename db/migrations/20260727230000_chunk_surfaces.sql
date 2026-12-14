-- +micrate Up

-- Usage tracking for knowledge chunks (item: which lessons/findings are most
-- useful). An EVENT LOG, not a counter column: chunks are content-addressed
-- (identity = content), so mutable usage state lives separately. One row per
-- surfacing event; "most surfaced" queries aggregate over it.
CREATE TABLE chunk_surfaces (
  surface_id  bigserial PRIMARY KEY,
  chunk_id    bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  surfaced_at timestamptz NOT NULL DEFAULT now(),
  source      text NOT NULL CHECK (source IN ('search','digest','related','context'))
);
CREATE INDEX chunk_surfaces_chunk_idx ON chunk_surfaces (chunk_id, surfaced_at);
CREATE INDEX chunk_surfaces_time_idx  ON chunk_surfaces (surfaced_at);

-- +micrate Down
DROP TABLE chunk_surfaces;
