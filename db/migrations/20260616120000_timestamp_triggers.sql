-- +micrate Up

-- Keep updated_at columns honest at the DB layer, independent of which code path
-- does the write. Two behaviours:
--   1. A row's own updated_at is bumped on every UPDATE (BEFORE trigger), so no
--      writer can forget it.
--   2. A document's updated_at tracks "file touched": it is bumped whenever any
--      of its chunks is inserted, updated, or deleted (AFTER trigger on chunks).
-- Existing import-time values are left as the import constant; these triggers
-- only affect writes from here on.

-- +micrate StatementBegin
CREATE OR REPLACE FUNCTION kb_set_updated_at() RETURNS trigger AS $$
BEGIN
  NEW.updated_at = now();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd

-- +micrate StatementBegin
CREATE OR REPLACE FUNCTION kb_touch_document() RETURNS trigger AS $$
BEGIN
  UPDATE documents SET updated_at = now()
   WHERE document_id = COALESCE(NEW.document_id, OLD.document_id);
  RETURN NULL;  -- AFTER trigger: return value is ignored
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd

CREATE TRIGGER chunks_set_updated_at    BEFORE UPDATE ON chunks    FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();
CREATE TRIGGER documents_set_updated_at BEFORE UPDATE ON documents FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();
CREATE TRIGGER projects_set_updated_at  BEFORE UPDATE ON projects  FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();

CREATE TRIGGER chunks_touch_document
  AFTER INSERT OR UPDATE OR DELETE ON chunks
  FOR EACH ROW EXECUTE FUNCTION kb_touch_document();

-- +micrate Down

DROP TRIGGER IF EXISTS chunks_touch_document ON chunks;
DROP TRIGGER IF EXISTS projects_set_updated_at ON projects;
DROP TRIGGER IF EXISTS documents_set_updated_at ON documents;
DROP TRIGGER IF EXISTS chunks_set_updated_at ON chunks;
DROP FUNCTION IF EXISTS kb_touch_document();
DROP FUNCTION IF EXISTS kb_set_updated_at();
