-- +micrate Up

-- Chunk <-> page becomes many-to-many. Until now `chunks.document_id` was a single
-- NOT-NULL FK, so a chunk that belongs on several pages (the dual-filing of a lesson
-- under both a project file and topic files) was stored as N byte-identical rows.
-- A chunk is now pure content (heading + body + kind); `chunk_placements` records
-- every document it appears in, with a per-document position. Identical content of
-- the same kind is ONE canonical record, placeable into many documents even across
-- unrelated projects. Project association therefore moves OFF the chunk and is
-- derived through placements -> documents -> project.

CREATE TABLE chunk_placements (
  document_id bigint NOT NULL REFERENCES documents(document_id) ON DELETE CASCADE,
  chunk_id    bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  position    int    NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (document_id, chunk_id)
);
CREATE UNIQUE INDEX chunk_placements_doc_pos_uidx ON chunk_placements (document_id, position);
CREATE INDEX chunk_placements_chunk_idx ON chunk_placements (chunk_id);

-- Every existing chunk becomes exactly one placement in its current document.
INSERT INTO chunk_placements (document_id, chunk_id, position)
SELECT document_id, chunk_id, position FROM chunks;

-- Collapse duplicate rows that share the same content into one survivor (the lowest
-- chunk_id). Identity is content-only — the chunks_content_hash_uidx created below is
-- unique on content_hash ALONE, so we must dedup on the same key or that index would
-- fail on two same-content chunks of different kinds. The survivor's kind wins.
-- content_hash already normalizes heading case/whitespace and blank-line runs, so
-- cosmetically-different copies fold together.
CREATE TABLE chunk_merge_map AS
SELECT c.chunk_id AS dup_id, m.keep_id
FROM chunks c
JOIN (
  SELECT content_hash, min(chunk_id) AS keep_id
  FROM chunks
  GROUP BY content_hash
  HAVING count(*) > 1
) m ON m.content_hash = c.content_hash
WHERE c.chunk_id <> m.keep_id;

-- Repoint each loser's placements onto the survivor, unless the survivor is already
-- placed in that document (then the placement is redundant and dropped below).
UPDATE chunk_placements cp
SET chunk_id = mm.keep_id
FROM chunk_merge_map mm
WHERE cp.chunk_id = mm.dup_id
  AND NOT EXISTS (
    SELECT 1 FROM chunk_placements x
    WHERE x.document_id = cp.document_id AND x.chunk_id = mm.keep_id
  );

DELETE FROM chunk_placements cp
USING chunk_merge_map mm
WHERE cp.chunk_id = mm.dup_id;

-- Move the losers' tags and topics onto the survivor (additive union).
INSERT INTO chunk_topics (chunk_id, topic_id)
SELECT mm.keep_id, ct.topic_id
FROM chunk_topics ct
JOIN chunk_merge_map mm ON mm.dup_id = ct.chunk_id
ON CONFLICT DO NOTHING;

INSERT INTO chunk_tags (chunk_id, tag_name)
SELECT mm.keep_id, ck.tag_name
FROM chunk_tags ck
JOIN chunk_merge_map mm ON mm.dup_id = ck.chunk_id
ON CONFLICT DO NOTHING;

-- Delete the now-redundant duplicate chunks (their tags/topics cascade away).
DELETE FROM chunks c
USING chunk_merge_map mm
WHERE c.chunk_id = mm.dup_id;

DROP TABLE chunk_merge_map;

-- The "file touched" bookkeeping moves to placements: a chunk no longer owns a
-- single document, so the old chunks_touch_document trigger (which read
-- NEW.document_id) is replaced below by placement- and content-aware triggers.
DROP TRIGGER IF EXISTS chunks_touch_document ON chunks;

-- The document-scoped uniqueness and ordering columns now live in chunk_placements.
DROP INDEX IF EXISTS chunks_document_content_hash_uidx;
DROP INDEX IF EXISTS chunks_doc_idx;
DROP INDEX IF EXISTS chunks_project_idx;
ALTER TABLE chunks DROP COLUMN position;
ALTER TABLE chunks DROP COLUMN document_id;
ALTER TABLE chunks DROP COLUMN project_id;

-- Structural invariant: a chunk is uniquely identified by its content alone.
-- Identical content is ONE record regardless of kind, shared via placements. This
-- makes insert-time reuse a safe upsert and prevents the duplication returning. The
-- old non-unique content_hash index is now redundant with this unique one.
DROP INDEX IF EXISTS chunks_hash_idx;
CREATE UNIQUE INDEX chunks_content_hash_uidx ON chunks (content_hash);

-- The canonical "home" document of a chunk (its earliest-created placement). Search,
-- read, and recent each need a single representative file_path per chunk so a shared
-- chunk surfaces once, not once per page.
CREATE VIEW chunk_home AS
SELECT DISTINCT ON (cp.chunk_id) cp.chunk_id, cp.document_id
FROM chunk_placements cp
ORDER BY cp.chunk_id, cp.document_id;

-- Garbage-collect a chunk the moment it loses its last placement (e.g. when a
-- document is deleted and cascades its placements away). Deleting the chunk itself
-- cascades its remaining placements, but by then none match, so this never recurses.
-- +micrate StatementBegin
CREATE FUNCTION delete_orphan_chunk() RETURNS trigger AS $$
BEGIN
  DELETE FROM chunks c
  WHERE c.chunk_id = OLD.chunk_id
    AND NOT EXISTS (SELECT 1 FROM chunk_placements p WHERE p.chunk_id = OLD.chunk_id);
  RETURN OLD;
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd

CREATE TRIGGER chunk_placements_orphan_cleanup
AFTER DELETE ON chunk_placements
FOR EACH ROW EXECUTE FUNCTION delete_orphan_chunk();

-- "File touched" bookkeeping for the M2M world: adding or removing a chunk from a
-- document touches that document.
-- +micrate StatementBegin
CREATE FUNCTION kb_touch_placement_document() RETURNS trigger AS $$
BEGIN
  UPDATE documents SET updated_at = now()
   WHERE document_id = COALESCE(NEW.document_id, OLD.document_id);
  RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd

CREATE TRIGGER chunk_placements_touch_document
AFTER INSERT OR DELETE ON chunk_placements
FOR EACH ROW EXECUTE FUNCTION kb_touch_placement_document();

-- Editing a shared chunk's content touches every document it appears on.
-- +micrate StatementBegin
CREATE FUNCTION kb_touch_chunk_documents() RETURNS trigger AS $$
BEGIN
  UPDATE documents SET updated_at = now()
   WHERE document_id IN (SELECT document_id FROM chunk_placements WHERE chunk_id = NEW.chunk_id);
  RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd

CREATE TRIGGER chunks_touch_documents
AFTER UPDATE ON chunks
FOR EACH ROW EXECUTE FUNCTION kb_touch_chunk_documents();

-- +micrate Down

DROP TRIGGER IF EXISTS chunks_touch_documents ON chunks;
DROP FUNCTION IF EXISTS kb_touch_chunk_documents();
DROP TRIGGER IF EXISTS chunk_placements_touch_document ON chunk_placements;
DROP FUNCTION IF EXISTS kb_touch_placement_document();

DROP TRIGGER IF EXISTS chunk_placements_orphan_cleanup ON chunk_placements;
DROP FUNCTION IF EXISTS delete_orphan_chunk();
DROP VIEW IF EXISTS chunk_home;
DROP INDEX IF EXISTS chunks_content_hash_uidx;
CREATE INDEX chunks_hash_idx ON chunks (content_hash);

ALTER TABLE chunks ADD COLUMN document_id bigint REFERENCES documents(document_id) ON DELETE CASCADE;
ALTER TABLE chunks ADD COLUMN position int;
ALTER TABLE chunks ADD COLUMN project_id bigint REFERENCES projects(project_id);

-- Restore single-home columns from the canonical placement. Chunks that were merged
-- away cannot be recreated (their rows are gone) and their extra placements collapse
-- onto the surviving home document.
UPDATE chunks c
SET document_id = ch.document_id, position = ch.position
FROM (
  SELECT DISTINCT ON (chunk_id) chunk_id, document_id, position
  FROM chunk_placements
  ORDER BY chunk_id, document_id
) ch
WHERE c.chunk_id = ch.chunk_id;

UPDATE chunks c SET project_id = d.project_id
FROM documents d WHERE d.document_id = c.document_id;

ALTER TABLE chunks ALTER COLUMN document_id SET NOT NULL;
ALTER TABLE chunks ALTER COLUMN position SET NOT NULL;
CREATE INDEX chunks_doc_idx ON chunks (document_id, position);
CREATE INDEX chunks_project_idx ON chunks (project_id);
CREATE UNIQUE INDEX chunks_document_content_hash_uidx ON chunks (document_id, content_hash);

CREATE TRIGGER chunks_touch_document
AFTER INSERT OR UPDATE OR DELETE ON chunks
FOR EACH ROW EXECUTE FUNCTION kb_touch_document();

DROP TABLE IF EXISTS chunk_placements;
