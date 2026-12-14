-- +micrate Up

-- Enhancement attribution is separate from original authorship/review provenance.
-- Full before/after snapshots and the incoming proposal make each edit reversible.
CREATE TABLE chunk_enhancements (
  revision_id bigserial PRIMARY KEY,
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  model text NOT NULL CHECK (char_length(btrim(model)) BETWEEN 1 AND 300),
  enhanced_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  operation text NOT NULL CHECK (operation IN ('repair', 'integrate')),
  prompt_version text NOT NULL,
  context_ids bigint[] NOT NULL,
  snapshot_fingerprints jsonb NOT NULL,
  before_snapshot jsonb NOT NULL,
  after_snapshot jsonb NOT NULL,
  proposal jsonb NOT NULL,
  proposal_fingerprint text NOT NULL,
  UNIQUE (chunk_id, proposal_fingerprint)
);
CREATE INDEX chunk_enhancements_latest_idx ON chunk_enhancements (chunk_id, revision_id DESC);

-- +micrate Down
DROP TABLE IF EXISTS chunk_enhancements;
