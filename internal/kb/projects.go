package kb

import (
	"context"
	"time"
)

// ProjectStat is the project overview row used by project listings: content
// volume, session volume, and the newest dated chunk.
type ProjectStat struct {
	Name         string
	Kind         string
	ChunkCount   int
	SessionCount int
	LastActivity *time.Time
}

// UpsertProject inserts or refreshes a project by name and returns its id.
// The write-tools path creates coding projects by default, as the Crystal repo
// does when no kind/description is supplied.
func (r *Repo) UpsertProject(ctx context.Context, name string) (int64, error) {
	return r.UpsertProjectWithKind(ctx, name, "coding", "")
}

// UpsertProjectWithKind is the full Crystal upsert shape for callers that know
// whether they are creating a coding or document project. An empty description
// leaves an existing description untouched.
func (r *Repo) UpsertProjectWithKind(ctx context.Context, name, kind, description string) (int64, error) {
	var descriptionArg any
	if description != "" {
		descriptionArg = description
	}
	var id int64
	err := r.Pool.QueryRow(ctx,
		`INSERT INTO projects (name, kind, description) VALUES ($1, $2, $3)
		 ON CONFLICT (name) DO UPDATE SET
		   kind = EXCLUDED.kind,
		   description = COALESCE(EXCLUDED.description, projects.description),
		   updated_at = now()
		 RETURNING project_id`,
		name, kind, descriptionArg,
	).Scan(&id)
	return id, err
}

// ProjectID resolves a project name. The boolean is false when it is unknown.
func (r *Repo) ProjectID(ctx context.Context, name string) (int64, bool, error) {
	var id int64
	err := r.Pool.QueryRow(ctx, `SELECT project_id FROM projects WHERE name = $1`, name).Scan(&id)
	if isNoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// ProjectsWithStats lists projects with distinct chunk/session counts and the
// newest chunk date, most recently active first. Membership is derived through
// placements, so a shared chunk counts for every project whose pages place it.
func (r *Repo) ProjectsWithStats(ctx context.Context) ([]ProjectStat, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT p.name, p.kind, count(DISTINCT c.chunk_id)::int,
		   count(DISTINCT c.chunk_id) FILTER (WHERE c.kind = 'session')::int, max(c.chunk_date)
		 FROM projects p
		 LEFT JOIN documents d ON d.project_id = p.project_id
		 LEFT JOIN chunk_placements cp ON cp.document_id = d.document_id
		 LEFT JOIN chunks c ON c.chunk_id = cp.chunk_id
		 GROUP BY p.name, p.kind ORDER BY max(c.chunk_date) DESC NULLS LAST, p.name`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ProjectStat, 0)
	for rows.Next() {
		var stat ProjectStat
		if err := rows.Scan(&stat.Name, &stat.Kind, &stat.ChunkCount, &stat.SessionCount, &stat.LastActivity); err != nil {
			return nil, err
		}
		out = append(out, stat)
	}
	return out, rows.Err()
}

// KindBreakdown counts distinct chunks by kind for one project, again through
// placements rather than any project column on the content row.
func (r *Repo) KindBreakdown(ctx context.Context, project string) (map[string]int, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT c.kind, count(DISTINCT c.chunk_id)::int FROM chunks c
		 JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id
		 JOIN projects p ON p.project_id = d.project_id
		 WHERE p.name = $1 GROUP BY c.kind`,
		project,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]int)
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		out[kind] = count
	}
	return out, rows.Err()
}
