-- +micrate Up

-- A lightweight Trello/Jira board over the same project axis as chunks. A ticket
-- IS a "note": a card with a title + markdown body, a status column, a priority,
-- and a per-project human number (<project>-<n>, Jira-style). Tickets are an
-- operational concern living beside the knowledge chunks — separate tables, but
-- they share the tag registry and surface in the same search.
--
-- Design choices (consistent with the rest of the schema):
--   * Soft-delete via archived_at — a card is never hard-deleted.
--   * The human ref (<project>-<number>) is COMPUTED on read (project.name ||
--     '-' || number), not stored: it survives a project rename and can't drift.
--     UNIQUE(project_id, number) + the unique project name already make it unique.
--   * Normalized tags via a ticket_tags junction (mirrors chunk_tags), not text[].

-- Per-project monotonic counter. One row per project that has tickets; the
-- "idea" bucket is just a project named 'idea', so the FK stays clean. Numbers
-- are never reused (the counter only ever increments), exactly like Jira.
CREATE TABLE ticket_counters (
  project_id  bigint PRIMARY KEY REFERENCES projects(project_id) ON DELETE CASCADE,
  last_number int NOT NULL DEFAULT 0
);

CREATE TABLE tickets (
  ticket_id   bigserial PRIMARY KEY,
  project_id  bigint NOT NULL REFERENCES projects(project_id),
  number      int    NOT NULL,                       -- per-project, from ticket_counters
  title       text   NOT NULL,
  body        text   NOT NULL DEFAULT '',
  status      text   NOT NULL DEFAULT 'new'
              CHECK (status IN ('new','backlog','in_progress','done')),
  priority    text   NOT NULL DEFAULT 'medium'
              CHECK (priority IN ('low','medium','high')),
  position    int    NOT NULL DEFAULT 0,             -- order within a status column
  search_tsv  tsvector,
  archived_at timestamptz,                           -- soft-delete (NULL = live)
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (project_id, number)
);
CREATE INDEX tickets_board_idx   ON tickets (status, position) WHERE archived_at IS NULL;
CREATE INDEX tickets_project_idx ON tickets (project_id);
CREATE INDEX tickets_tsv_idx     ON tickets USING GIN (search_tsv);

CREATE TABLE ticket_tags (
  ticket_id bigint NOT NULL REFERENCES tickets(ticket_id) ON DELETE CASCADE,
  tag_name  text   NOT NULL REFERENCES tags(name),
  PRIMARY KEY (ticket_id, tag_name)
);
CREATE INDEX ticket_tags_tag_idx ON ticket_tags (tag_name);

-- Reuse the shared updated_at trigger (defined in the timestamp_triggers
-- migration) so a ticket's updated_at is bumped on every UPDATE.
CREATE TRIGGER tickets_set_updated_at BEFORE UPDATE ON tickets
  FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();

-- +micrate Down

DROP TABLE IF EXISTS ticket_tags;
DROP TABLE IF EXISTS tickets;
DROP TABLE IF EXISTS ticket_counters;
