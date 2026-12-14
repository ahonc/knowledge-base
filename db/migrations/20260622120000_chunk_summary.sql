-- +micrate Up

-- Optional short summary for a chunk, displayed in search previews and
-- digest/context tools. Kept separate from the body so the renderer can
-- choose whether to emit it (default: not emitted, shown only by tools).
ALTER TABLE chunks ADD COLUMN summary text;

-- Include the summary in full-text search at weight C (below heading A,
-- tags B, and body D) so conceptual paraphrases in the summary help recall.
CREATE INDEX chunks_summary_trgm ON chunks USING GIN (summary gin_trgm_ops);

-- +micrate Down

DROP INDEX IF EXISTS chunks_summary_trgm;
ALTER TABLE chunks DROP COLUMN IF EXISTS summary;
