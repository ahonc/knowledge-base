-- +micrate Up

-- Binary assets (charts, screenshots, animations) become first-class records.
--
-- Until now a graphic existed only as a markdown image link inside a chunk body:
-- no title, no provenance, no way to search for it, and no way to tell a
-- re-downloaded duplicate from a new file. scripts/audit_assets.cr existed
-- precisely because the DB knew nothing about them.
--
-- The bytes deliberately stay on disk. Postgres holds the pointer and the
-- fingerprint, never the blob: the KB is a text corpus and a 3 MB image adds
-- nothing to full-text search, dump size, or replication that a path does not.

CREATE TABLE assets (
  asset_id   bigserial PRIMARY KEY,
  -- Path relative to the KB root, e.g. docs/climate/assets/climate_escalator.gif.
  -- Unique: one row per location on disk.
  path       text NOT NULL UNIQUE,
  -- Content identity. md5 is the right tool here because the job is dedup and
  -- lookup, not tamper-resistance: it answers "do I already have this file under
  -- another name", "did this file change behind my back", and "where did this
  -- file move to". Not unique — two paths legitimately holding identical bytes is
  -- a curation finding for the audit to report, not a constraint to reject.
  md5        text NOT NULL,
  bytes      bigint NOT NULL,
  -- Human label used by the handbook UI, e.g. "The Escalator — cherry-picked
  -- cooling vs the real trend". Nullable so seeding can run before curation.
  title      text,
  -- Where the graphic itself came from (skepticalscience.com/graphics.php?g=47),
  -- as opposed to the papers the surrounding note cites. Nullable and left NULL
  -- when unrecoverable — a guessed attribution is worse than none.
  source_url text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX assets_md5_idx ON assets (md5);

-- Search aliases: the words someone might actually type to find this graphic.
-- "stairs" and "schody" both have to reach the escalator GIF, and neither word
-- appears anywhere in the corpus.
--
-- Normalised to one row per keyword rather than a delimited column, and kept out
-- of the `tags` registry on purpose: a tag answers "show me everything related"
-- and is judged by whether the whole result set belongs together, while these
-- answer "find this one thing". Mixing them would fill the tag cloud with noise.
CREATE TABLE asset_keywords (
  asset_id bigint NOT NULL REFERENCES assets(asset_id) ON DELETE CASCADE,
  -- Stored lowercase and trimmed by the repo layer, so lookup is a plain equality
  -- or prefix match with no per-query normalisation.
  keyword  text NOT NULL,
  PRIMARY KEY (asset_id, keyword)
);

CREATE INDEX asset_keywords_keyword_idx ON asset_keywords (keyword);

-- Which notes an asset illustrates. Many-to-many for the same reason
-- chunk_placements is: wzrost_poziomu_morza_do_2100.png already answers both
-- "how much will sea level rise" and "which countries are most exposed".
CREATE TABLE asset_placements (
  asset_id   bigint NOT NULL REFERENCES assets(asset_id) ON DELETE CASCADE,
  chunk_id   bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (asset_id, chunk_id)
);

CREATE INDEX asset_placements_chunk_idx ON asset_placements (chunk_id);

CREATE TRIGGER assets_set_updated_at
  BEFORE UPDATE ON assets
  FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();

-- +micrate Down

DROP TRIGGER IF EXISTS assets_set_updated_at ON assets;
DROP TABLE IF EXISTS asset_placements;
DROP TABLE IF EXISTS asset_keywords;
DROP TABLE IF EXISTS assets;
