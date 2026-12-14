-- +micrate Up

-- Dirty-document tracking for the incremental exporter: every write path marks
-- the affected document; the server sweeper exports ONLY marked documents and
-- clears the marks, so the frozen markdown mirror stays fresh without
-- re-rendering 1,500 files after every change.
CREATE TABLE dirty_documents (
  document_id bigint PRIMARY KEY REFERENCES documents(document_id) ON DELETE CASCADE,
  dirty_at    timestamptz NOT NULL DEFAULT now()
);

-- +micrate Down
DROP TABLE dirty_documents;
