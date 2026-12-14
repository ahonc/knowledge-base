-- +micrate Up

-- Two-tier task model + project domains + ticket↔chunk links.
--
-- ITEMS: the capture tier for checkbox/task lines extracted OUT of plan chunks
-- (2026-07-26 decision: checkboxes must not live in chunk bodies — the table is
-- canonical, markdown becomes narrative-only). One row per DISTINCT item per
-- project (the same line appeared up to 37x across appended plan sections).
-- An item may be promoted onto the board by linking it to a ticket.
--
-- TICKET_CHUNKS: M:N between tickets and knowledge chunks — a plan section is
-- the spec of a ticket; a session handoff records what advanced it.
--
-- DOMAINS: dictionary model for project grouping (physics, games, reffine, …).
-- A domain is a label, never part of project identity, so ticket refs stay short.

CREATE TABLE items (
  item_id     bigserial PRIMARY KEY,
  project_id  bigint NOT NULL REFERENCES projects(project_id),
  chunk_id    bigint REFERENCES chunks(chunk_id) ON DELETE SET NULL, -- capture provenance
  text        text   NOT NULL,
  status      text   NOT NULL DEFAULT 'open'
              CHECK (status IN ('open','done','dropped')),
  position    int    NOT NULL DEFAULT 0,      -- order within the source chunk
  ticket_id   bigint REFERENCES tickets(ticket_id) ON DELETE SET NULL, -- promotion link
  legacy_ref  text,                            -- "P13", "M2" when derivable from context
  done_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
-- One live row per (project, normalized text): the append-rot dedup, enforced.
CREATE UNIQUE INDEX items_live_text_uidx
  ON items (project_id, md5(lower(btrim(text)))) WHERE status <> 'dropped';
CREATE INDEX items_project_idx ON items (project_id) WHERE status = 'open';
CREATE INDEX items_ticket_idx  ON items (ticket_id) WHERE ticket_id IS NOT NULL;

CREATE TRIGGER items_set_updated_at BEFORE UPDATE ON items
  FOR EACH ROW EXECUTE FUNCTION kb_set_updated_at();

CREATE TABLE ticket_chunks (
  ticket_id bigint NOT NULL REFERENCES tickets(ticket_id) ON DELETE CASCADE,
  chunk_id  bigint NOT NULL REFERENCES chunks(chunk_id)  ON DELETE CASCADE,
  role      text   NOT NULL DEFAULT 'note' CHECK (role IN ('spec','note')),
  PRIMARY KEY (ticket_id, chunk_id)
);

ALTER TABLE tickets ADD COLUMN legacy_ref text;  -- "P13", "M2" from plan migration

CREATE TABLE domains (
  domain_id   bigserial PRIMARY KEY,
  name        text NOT NULL UNIQUE,
  description text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE projects
  ADD COLUMN domain_id bigint REFERENCES domains(domain_id) ON DELETE SET NULL;

-- +micrate Down
ALTER TABLE projects DROP COLUMN domain_id;
DROP TABLE domains;
ALTER TABLE tickets DROP COLUMN legacy_ref;
DROP TABLE ticket_chunks;
DROP TABLE items;
