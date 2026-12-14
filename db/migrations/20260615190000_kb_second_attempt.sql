-- +micrate Up

-- Second-attempt knowledge-base schema (project-centric).
--
-- The first attempt keyed chunks on (file_path, heading_slug) with a partial
-- unique index. Two chunks that slugified to the same heading collided and one
-- was silently dropped on upsert. This schema fixes that structurally: the
-- surrogate `chunk_id` is the ONLY identity. The old file/slug pair survives
-- as plain attributes (for export ordering and addressing), never as a
-- uniqueness key, so a write can no longer overwrite an unrelated chunk.

CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS unaccent;

-- A project is a directory in the KB: a coding project (has source / git) or a
-- document project. `chunk.project_id` is NULLABLE on purpose — topic-keyed
-- knowledge (findings/lessons), cv entries, and the special docs files belong
-- to no project, and a real NULL beats a fake "global" project.
CREATE TABLE projects (
  project_id  bigserial PRIMARY KEY,
  name        text NOT NULL UNIQUE,                 -- directory-derived, e.g. "xnet"
  kind        text NOT NULL DEFAULT 'coding'
              CHECK (kind IN ('coding', 'document')),
  description text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- A document is one source markdown file: the unit of EXPORT. Filenames matter
-- (plans / sessions / docs / about must round-trip), so we store the path to
-- reproduce files exactly. This is a lightweight container — file-level
-- metadata plus the preamble (text before the first heading). Chunk identity
-- does NOT depend on it.
CREATE TABLE documents (
  document_id  bigserial PRIMARY KEY,
  file_path    text NOT NULL UNIQUE,                -- relative to KB root, e.g. "plans/xnet.md"
  directory    text NOT NULL,                       -- top-level dir: findings, sessions, ...
  project_id   bigint REFERENCES projects(project_id),
  frontmatter  text,                                -- raw YAML frontmatter block (between --- fences), verbatim
  preamble     text,                                -- text before the first heading
  content_hash text,                                -- of the source file at import (audit)
  file_mtime   timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX documents_dir_idx     ON documents (directory);
CREATE INDEX documents_project_idx ON documents (project_id);

-- chunks = the canonical content unit. `chunk_id` IS the key. `kind` is the
-- content type and doubles as the findings/lessons discriminator. heading_slug
-- and (document_id, position) are addressing/ordering attributes only.
CREATE TABLE chunks (
  chunk_id      bigserial PRIMARY KEY,
  document_id   bigint NOT NULL REFERENCES documents(document_id) ON DELETE CASCADE,
  project_id    bigint REFERENCES projects(project_id),
  kind          text NOT NULL
                CHECK (kind IN ('finding','lesson','about','plan','session','doc','cv_demo','cv_tech','memory')),
  position      int  NOT NULL,                       -- order within the source document
  heading       text NOT NULL,
  heading_level int  NOT NULL,
  heading_slug  text NOT NULL,
  body          text NOT NULL,
  word_count    int  NOT NULL,
  chunk_date    date,                                -- nullable (cv ranges / missing dates)
  content_hash  text NOT NULL,                       -- normalized(heading+body) for dedup + audit
  search_tsv    tsvector,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX chunks_doc_idx      ON chunks (document_id, position);
CREATE INDEX chunks_project_idx  ON chunks (project_id);
CREATE INDEX chunks_kind_idx     ON chunks (kind);
CREATE INDEX chunks_tsv_idx      ON chunks USING GIN (search_tsv);
CREATE INDEX chunks_heading_trgm ON chunks USING GIN (heading gin_trgm_ops);
CREATE INDEX chunks_hash_idx     ON chunks (content_hash);

-- Topics: the primary axis for findings/lessons (the filename), and a value-add
-- dimension for project-scoped chunks (language / tech / concept). Many-to-many.
CREATE TABLE topics (
  topic_id bigserial PRIMARY KEY,
  name     text NOT NULL UNIQUE
);
CREATE TABLE chunk_topics (
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  topic_id bigint NOT NULL REFERENCES topics(topic_id) ON DELETE CASCADE,
  PRIMARY KEY (chunk_id, topic_id)
);
CREATE INDEX chunk_topics_topic_idx ON chunk_topics (topic_id);

-- Tag registry (migrated from tags.json): canonical tags, weight, aliases.
CREATE TABLE tags (
  name        text PRIMARY KEY,
  alias_of    text REFERENCES tags(name),           -- non-null => this row is an alias
  weight      text,                                  -- 'primary' | 'secondary' | 'topic'
  description text
);
CREATE TABLE chunk_tags (
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  tag_name text   NOT NULL REFERENCES tags(name),
  PRIMARY KEY (chunk_id, tag_name)
);
CREATE INDEX chunk_tags_tag_idx ON chunk_tags (tag_name);

-- Time tracking: its own model, migrated from the monthly CSVs. The source is
-- badly duplicated (e.g. one entry repeated 14x); the unique constraint kills
-- duplicates on import (ON CONFLICT DO NOTHING) and prevents them going forward.
CREATE TABLE time_logs (
  time_log_id bigserial PRIMARY KEY,
  entry_date  date NOT NULL,
  time_from   text NOT NULL,                         -- "21:00", kept as written (some cross midnight)
  time_to     text NOT NULL,                         -- "23:30"
  project     text NOT NULL,                         -- project name as written in the CSV
  project_id  bigint REFERENCES projects(project_id),
  task        text NOT NULL,
  source      text,                                  -- "manual" | "session"
  kind        text NOT NULL DEFAULT 'private',       -- from filename: "...-private.csv"
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (entry_date, time_from, time_to, project, task, kind)
);
CREATE INDEX time_logs_date_idx    ON time_logs (entry_date);
CREATE INDEX time_logs_project_idx ON time_logs (project);

-- +micrate Down

DROP TABLE IF EXISTS time_logs;
DROP TABLE IF EXISTS chunk_tags;
DROP TABLE IF EXISTS tags;
DROP TABLE IF EXISTS chunk_topics;
DROP TABLE IF EXISTS topics;
DROP TABLE IF EXISTS chunks;
DROP TABLE IF EXISTS documents;
DROP TABLE IF EXISTS projects;
