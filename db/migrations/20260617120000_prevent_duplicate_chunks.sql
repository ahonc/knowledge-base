-- +micrate Up

-- Remove exact duplicates within the same document before enforcing uniqueness.
-- Keeps the oldest (lowest chunk_id) survivor; attached tags/topics cascade.
DELETE FROM chunks
WHERE chunk_id NOT IN (
  SELECT min(chunk_id)
  FROM chunks
  GROUP BY document_id, content_hash
);

-- Prevent the same section from being inserted twice under one source file.
CREATE UNIQUE INDEX chunks_document_content_hash_uidx
  ON chunks (document_id, content_hash);

-- +micrate Down

DROP INDEX IF EXISTS chunks_document_content_hash_uidx;
-- Intentionally cannot restore deleted duplicates.
