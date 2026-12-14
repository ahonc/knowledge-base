-- +micrate Up

-- The evidence behind an answer, as rows instead of prose. Measured against the
-- handbook corpus, 95 of 169 source links are reports, datasets or portals
-- (IPCC, eur-lex, IEA, NOAA, Our World in Data) and only 74 are journal
-- articles — so this is "credible sources", not "papers", and everything except
-- a title and a URL is optional. Requiring a DOI would have excluded the
-- majority of what we actually cite.
--
-- Duplicates across chunks are allowed and expected: the same paper backs many
-- answers. Deduplication is per chunk only. A shared source table with a
-- many-to-many join is a later decision, deliberately not taken here.
--
-- Retracted records are refused at the API boundary and never stored. A
-- retraction that happens *after* a row is written is out of scope, so there is
-- no `retracted` column to sit here half-maintained and mislead a later reader.
CREATE TABLE credible_sources (
  source_id bigserial PRIMARY KEY,
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN
    ('journal_article', 'report', 'dataset', 'news', 'reference', 'other')),
  title text NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 500),
  url text NOT NULL CHECK (char_length(btrim(url)) BETWEEN 1 AND 2000),
  doi text CHECK (doi IS NULL OR char_length(btrim(doi)) BETWEEN 1 AND 300),
  authors text CHECK (authors IS NULL OR char_length(btrim(authors)) BETWEEN 1 AND 2000),
  year int CHECK (year IS NULL OR year BETWEEN 1500 AND 2200),
  journal text CHECK (journal IS NULL OR char_length(btrim(journal)) BETWEEN 1 AND 500),
  abstract text CHECK (abstract IS NULL OR char_length(abstract) <= 20000),
  provider text CHECK (provider IS NULL OR char_length(btrim(provider)) BETWEEN 1 AND 100),
  created_by text NOT NULL CHECK (char_length(btrim(created_by)) BETWEEN 1 AND 100),
  created_at timestamptz NOT NULL DEFAULT now(),

  -- Generated rather than trigger-maintained: lower/btrim/regexp_replace are all
  -- IMMUTABLE, so unlike the unaccent() normalization on questions these can be
  -- computed by the column itself and indexed directly.
  -- 'https://WWW.Nature.com/articles/abc/' and 'http://nature.com/articles/abc'
  -- collapse to the same value, as do 'https://doi.org/10.1038/ABC' and
  -- 'DOI:10.1038/abc'.
  normalized_url text GENERATED ALWAYS AS (
    regexp_replace(regexp_replace(lower(btrim(url)), '^https?://(www\.)?', ''), '[/#?]+$', '')
  ) STORED,
  normalized_doi text GENERATED ALWAYS AS (
    nullif(regexp_replace(lower(btrim(coalesce(doi, ''))), '^(https?://(dx\.)?doi\.org/|doi:)', ''), '')
  ) STORED
);

CREATE INDEX credible_sources_chunk_idx ON credible_sources (chunk_id);

-- The certain duplicate: the same URL cited twice on one answer. Enforced by the
-- database so a racing append cannot slip past the application check.
CREATE UNIQUE INDEX credible_sources_chunk_url_idx ON credible_sources (chunk_id, normalized_url);

-- The other certain duplicate: same DOI, any URL form. Partial because most rows
-- have no DOI, and because a partial index is only usable when the planner can
-- prove the predicate — `WHERE normalized_doi = $1` qualifies, and that is the
-- only way this is queried.
CREATE UNIQUE INDEX credible_sources_chunk_doi_idx ON credible_sources (chunk_id, normalized_doi)
  WHERE normalized_doi IS NOT NULL;

-- Backs the fuzzy fallback for sources that carry neither a DOI nor a repeated
-- URL: equal year plus a similar title and author list. pg_trgm is already
-- installed for question matching.
CREATE INDEX credible_sources_title_trgm_idx ON credible_sources USING gin (title gin_trgm_ops);

-- Superseded by the table above. It never held a row: every existing
-- bibliography lives in chunk body prose, which the backfill script reads.
ALTER TABLE chunk_provenance DROP COLUMN sources;

-- Appending sources is a third write operation, and it shares the retry ledger
-- so a timed-out append replays instead of double-inserting.
ALTER TABLE knowledge_api_requests DROP CONSTRAINT knowledge_api_requests_operation_check;
ALTER TABLE knowledge_api_requests ADD CONSTRAINT knowledge_api_requests_operation_check
  CHECK (operation IN ('questions', 'knowledge', 'sources'));

-- +micrate Down
ALTER TABLE knowledge_api_requests DROP CONSTRAINT knowledge_api_requests_operation_check;
DELETE FROM knowledge_api_requests WHERE operation = 'sources';
ALTER TABLE knowledge_api_requests ADD CONSTRAINT knowledge_api_requests_operation_check
  CHECK (operation IN ('questions', 'knowledge'));
ALTER TABLE chunk_provenance ADD COLUMN sources jsonb NOT NULL DEFAULT '[]'::jsonb
  CHECK (jsonb_typeof(sources) = 'array');
DROP TABLE IF EXISTS credible_sources;
