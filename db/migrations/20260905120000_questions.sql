-- +micrate Up

-- Questions include assertions: each is wording that linked knowledge addresses,
-- not a claim that the linked knowledge agrees with it. Similar rows may coexist.
CREATE TABLE questions (
  question_id bigserial PRIMARY KEY,
  text text NOT NULL CHECK (char_length(btrim(text)) BETWEEN 1 AND 2000),
  normalized_text text NOT NULL,
  search_tsv tsvector NOT NULL,
  created_by text NOT NULL CHECK (char_length(btrim(created_by)) BETWEEN 1 AND 100),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Keep indexes correct after the manual SQL edits used for initial curation.
-- +micrate StatementBegin
CREATE FUNCTION questions_index_text() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.normalized_text := lower(btrim(regexp_replace(unaccent(NEW.text), '[[:space:]]+', ' ', 'g')));
  NEW.search_tsv := to_tsvector('simple', NEW.normalized_text);
  RETURN NEW;
END;
$$;
-- +micrate StatementEnd
CREATE TRIGGER questions_index_text BEFORE INSERT OR UPDATE OF text ON questions
  FOR EACH ROW EXECUTE FUNCTION questions_index_text();
CREATE INDEX questions_normalized_idx ON questions USING hash (normalized_text);
CREATE INDEX questions_tsv_idx ON questions USING gin (search_tsv);

CREATE TABLE question_chunks (
  question_id bigint NOT NULL REFERENCES questions(question_id) ON DELETE CASCADE,
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  created_by text NOT NULL CHECK (char_length(btrim(created_by)) BETWEEN 1 AND 100),
  review_status text NOT NULL DEFAULT 'unreviewed'
    CHECK (review_status IN ('unreviewed', 'reviewed', 'rejected')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (question_id, chunk_id)
);
CREATE INDEX question_chunks_chunk_idx ON question_chunks (chunk_id);

-- Absence means provenance has not been recorded, not that a legacy chunk was reviewed.
CREATE TABLE chunk_provenance (
  chunk_id bigint PRIMARY KEY REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  created_by text NOT NULL CHECK (char_length(btrim(created_by)) BETWEEN 1 AND 100),
  generated boolean NOT NULL,
  review_status text NOT NULL DEFAULT 'unreviewed'
    CHECK (review_status IN ('unreviewed', 'reviewed', 'rejected')),
  sources jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(sources) = 'array'),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- A retry replays the committed result. Different payloads cannot reuse the key.
-- This ledger is committed in the SAME transaction as chunks and assignments.
CREATE TABLE knowledge_api_requests (
  created_by text NOT NULL,
  request_id text NOT NULL CHECK (char_length(btrim(request_id)) BETWEEN 1 AND 200),
  operation text NOT NULL CHECK (operation IN ('questions', 'knowledge')),
  payload jsonb NOT NULL,
  response jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (created_by, request_id)
);

-- +micrate Down
DROP TABLE IF EXISTS knowledge_api_requests;
DROP TABLE IF EXISTS chunk_provenance;
DROP TABLE IF EXISTS question_chunks;
DROP TABLE IF EXISTS questions;
DROP FUNCTION IF EXISTS questions_index_text();
