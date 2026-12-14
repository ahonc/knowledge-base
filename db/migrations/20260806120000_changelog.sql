-- +micrate Up

-- Per-project changelog derived from git history.
--
-- Unlike every other table here, this one is NOT canonical: the repos are. Each
-- row is a projection of one conventional commit, keyed by (project, commit
-- hash), so a re-scan is idempotent and cheap — no reconciliation, no deletes.
-- That is why there is no content hash and no chunk: a commit already has a
-- stable identity of its own.

-- Where the project's git repo lives. Filled in by the scanner's name matching
-- (see changelog.cr); nullable because most KB projects are plan namespaces or
-- topic pages with no repo of their own, and a few live outside the scan roots
-- and need this set by hand.
ALTER TABLE projects ADD COLUMN repo_path text;

CREATE TABLE changelog (
  entry_id     bigserial PRIMARY KEY,
  project_id   bigint NOT NULL REFERENCES projects(project_id) ON DELETE CASCADE,
  commit_hash  text NOT NULL,                   -- full 40-char sha
  committed_at timestamptz NOT NULL,            -- committer date (%cI)
  -- Conventional-commit type: feat / fix / perf today. Deliberately NOT a CHECK
  -- constraint — widening the set the scanner accepts must not require a migration.
  kind         text NOT NULL,
  breaking     boolean NOT NULL DEFAULT false,  -- the `!` in `feat(x)!: …`
  scope        text,                            -- the `(x)` in `feat(x): …`
  subject      text NOT NULL,                   -- the description after the colon
  author       text,
  UNIQUE (project_id, commit_hash)
);

CREATE INDEX changelog_project_time_idx ON changelog (project_id, committed_at DESC);
CREATE INDEX changelog_time_idx ON changelog (committed_at DESC);

-- +micrate Down
DROP TABLE changelog;
ALTER TABLE projects DROP COLUMN repo_path;
