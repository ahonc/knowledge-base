package kb

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// SearchParams are the filters accepted by Search. A zero Limit means the
// repository default (50, matching kb-mcp); zero Days means no recency filter.
type SearchParams struct {
	Query          string
	Tags           []string
	Kind           string
	Kinds          []string
	Project        string
	Topic          string
	IncludeTickets bool
	Offset         int
	Limit          int
	Days           *int
}

// DigestParams are the filters accepted by Digest. Tickets are never emitted
// in the rendered digest, even when they participate in the underlying search.
type DigestParams struct {
	Query   string
	Project string
	Topic   string
	Kind    string
	Days    *int
	Limit   int
}

const hitColumns = `
	c.chunk_id, d.file_path, c.kind, c.heading, coalesce(nullif(c.summary, ''), left(c.body, 200)),
	coalesce((SELECT array_agg(ct.tag_name ORDER BY ct.tag_name)
	          FROM chunk_tags ct WHERE ct.chunk_id = c.chunk_id), ARRAY[]::text[]),
	c.chunk_date, 'chunk'::text`

const chunkDocumentJoin = `JOIN chunk_home ch ON ch.chunk_id = c.chunk_id
JOIN documents d ON d.document_id = ch.document_id`

const hitFrom = `FROM chunks c ` + chunkDocumentJoin

const ticketColumns = `
	t.ticket_id, p.name || '-' || t.number::text, 'ticket'::text, t.title, left(t.body, 200),
	coalesce((SELECT array_agg(tt.tag_name ORDER BY tt.tag_name)
	          FROM ticket_tags tt WHERE tt.ticket_id = t.ticket_id), ARRAY[]::text[]),
	t.updated_at::date, 'ticket'::text`

const ticketFrom = `FROM tickets t JOIN projects p ON p.project_id = t.project_id`

type rankedHit struct {
	hit  Hit
	rank float64
}

// Search runs weighted full-text search across chunks and, when enabled,
// tickets. Tag filters require every tag after alias resolution. If lexical
// retrieval is empty, the same filtered search is retried with the trigram
// fallback used by the Crystal implementation.
func (r *Repo) Search(ctx context.Context, params SearchParams) ([]Hit, error) {
	return r.search(ctx, params, "search")
}

func (r *Repo) search(ctx context.Context, params SearchParams, recordSource string) ([]Hit, error) {
	if params.Offset < 0 {
		return nil, fmt.Errorf("offset must not be negative, got %d", params.Offset)
	}
	limit := params.Limit
	query := strings.TrimSpace(params.Query)

	tags := params.Tags
	if len(tags) != 0 {
		resolved, err := r.resolveTagAliases(ctx, tags)
		if err != nil {
			return nil, err
		}
		tags = resolved
	}

	// Each half must reach the end of the requested page: chunks and tickets
	// are interleaved only after both have been ranked.
	window := params.Offset + limit
	withTickets := params.IncludeTickets && params.Kind == "" && params.Topic == ""
	run := func(fuzzy bool) ([]rankedHit, error) {
		ranked, err := r.searchChunks(ctx, query, tags, params, window, fuzzy)
		if err != nil {
			return nil, err
		}
		if withTickets {
			ticketHits, err := r.searchTickets(ctx, query, tags, params.Project, window, fuzzy)
			if err != nil {
				return nil, err
			}
			ranked = append(ranked, ticketHits...)
		}
		return ranked, nil
	}

	ranked, err := run(false)
	if err != nil {
		return nil, err
	}
	if query != "" && len(ranked) == 0 {
		ranked, err = run(true)
		if err != nil {
			return nil, err
		}
	}

	// Stability is part of the user-visible ordering: the SQL halves already
	// break chunk ties by file path and ticket ties by update time, and the
	// cross-entity merge must not lose that deterministic order when rank/date
	// compare equal.
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].rank != ranked[j].rank {
			return ranked[i].rank > ranked[j].rank
		}
		return hitDateUnix(ranked[i].hit) > hitDateUnix(ranked[j].hit)
	})

	start := params.Offset
	if start > len(ranked) {
		start = len(ranked)
	}
	end := start + limit
	if end > len(ranked) {
		end = len(ranked)
	}
	hits := make([]Hit, 0, end-start)
	for _, rankedRow := range ranked[start:end] {
		hit := rankedRow.hit
		hit.RelevanceScore = rankedRow.rank
		hits = append(hits, hit)
	}

	if query != "" {
		hits, err = r.enrichWithHeadlines(ctx, hits, query)
		if err != nil {
			return nil, err
		}
	}
	if recordSource != "" {
		ids := make([]int64, 0, len(hits))
		for _, hit := range hits {
			if hit.Entity != "ticket" {
				ids = append(ids, hit.ID)
			}
		}
		r.recordSurfaces(ctx, ids, recordSource)
	}
	return hits, nil
}

func hitDateUnix(hit Hit) int64 {
	if hit.Date == nil {
		return 0
	}
	return hit.Date.Unix()
}

func (r *Repo) resolveTagAliases(ctx context.Context, requested []string) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT coalesce(t.alias_of, input.name) FROM unnest($1::text[]) input(name)
		 LEFT JOIN tags t ON t.name = input.name`,
		requested,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := make(map[string]bool, len(requested))
	resolved := make([]string, 0, len(requested))
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		if !seen[tag] {
			seen[tag] = true
			resolved = append(resolved, tag)
		}
	}
	return resolved, rows.Err()
}

func (r *Repo) enrichWithHeadlines(ctx context.Context, hits []Hit, query string) ([]Hit, error) {
	ids := make([]int64, 0, len(hits))
	for _, hit := range hits {
		if hit.Entity != "ticket" {
			ids = append(ids, hit.ID)
		}
	}
	if len(ids) == 0 {
		return hits, nil
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT chunk_id, ts_headline('english', left(body, 8000), plainto_tsquery('english', $1),
		   'StartSel=<mark>, StopSel=</mark>, MaxWords=40, MinWords=15, MaxFragments=1')
		 FROM chunks WHERE chunk_id = ANY($2)`,
		query, ids,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	headlines := make(map[int64]string, len(ids))
	for rows.Next() {
		var id int64
		var headline string
		if err := rows.Scan(&id, &headline); err != nil {
			return nil, err
		}
		headlines[id] = headline
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range hits {
		if headline, ok := headlines[hits[i].ID]; ok && hits[i].Entity != "ticket" {
			hits[i].Headline = headline
		}
	}
	return hits, nil
}

func (r *Repo) searchChunks(ctx context.Context, query string, tags []string, params SearchParams, limit int, fuzzy bool) ([]rankedHit, error) {
	conds := make([]string, 0)
	args := make([]any, 0, 8)
	if query != "" {
		args = append(args, query)
	}
	addArg := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}

	var rankExpr, order string
	if query != "" && fuzzy {
		rankExpr = `greatest(similarity(unaccent(c.heading), unaccent($1)),
			similarity(unaccent(coalesce(c.summary, '')), unaccent($1)),
			similarity(left(c.body, 8000), $1))::float8`
		conds = append(conds, `(similarity(unaccent(c.heading), unaccent($1)) > 0.2
			OR similarity(unaccent(coalesce(c.summary, '')), unaccent($1)) > 0.2
			OR similarity(left(c.body, 8000), $1) > 0.15)`)
		order = rankExpr + ` DESC, d.file_path`
	} else if query != "" {
		normalizedQuery := `lower(btrim(unaccent($1)))`
		aliasMatch := `c.chunk_id IN (SELECT ck.chunk_id FROM chunk_keywords ck
			WHERE lower(unaccent(ck.keyword)) = ` + normalizedQuery + `
			OR (position(' ' in ck.keyword) > 0 AND
			position(' ' || lower(unaccent(ck.keyword)) || ' ' in ' ' || ` + normalizedQuery + ` || ' ') > 0))`
		keywordHits := `(SELECT count(*) FROM chunk_keywords ck WHERE ck.chunk_id = c.chunk_id
			AND (ck.keyword = lower(btrim($1)) OR ck.keyword = ANY(string_to_array(lower(btrim($1)), ' '))))`
		rankExpr = `(ts_rank_cd(c.search_tsv, qq, 32) +
			greatest(0.5 * ` + keywordHits + `, CASE WHEN ` + aliasMatch + ` THEN 0.5 ELSE 0 END))::float8`
		// Union candidate ids before joining so the FTS side can still use the
		// GIN index; a plain OR over the stored vector and aliases scans chunks.
		conds = append(conds, `c.chunk_id IN (SELECT chunk_id FROM chunks WHERE search_tsv @@ qq
			UNION SELECT ck.chunk_id FROM chunk_keywords ck
			WHERE lower(unaccent(ck.keyword)) = `+normalizedQuery+`
			OR (position(' ' in ck.keyword) > 0 AND
			position(' ' || lower(unaccent(ck.keyword)) || ' ' in ' ' || `+normalizedQuery+` || ' ') > 0))`)
		order = rankExpr + ` DESC, d.file_path`
	} else {
		rankExpr = `0::float8`
		order = `c.chunk_date DESC NULLS LAST, d.file_path`
	}

	if params.Kind != "" {
		conds = append(conds, `c.kind = `+addArg(params.Kind))
	}
	if len(params.Kinds) != 0 {
		conds = append(conds, `c.kind = ANY(`+addArg(params.Kinds)+`::text[])`)
	}
	if params.Days != nil {
		conds = append(conds, `c.chunk_date >= (current_date - `+addArg(*params.Days)+`::int)`)
	}
	if params.Project != "" {
		conds = append(conds, `c.chunk_id IN (SELECT cp.chunk_id FROM chunk_placements cp
			JOIN documents d2 ON d2.document_id = cp.document_id
			WHERE d2.project_id = (SELECT project_id FROM projects WHERE name = `+addArg(params.Project)+`))`)
	}
	if params.Topic != "" {
		conds = append(conds, `c.chunk_id IN (SELECT ct.chunk_id FROM chunk_topics ct
			JOIN topics tp ON tp.topic_id = ct.topic_id WHERE tp.name = `+addArg(params.Topic)+`)`)
	}
	if len(tags) != 0 {
		tagArray := addArg(tags)
		tagCount := addArg(len(tags))
		conds = append(conds, `c.chunk_id IN (SELECT ct.chunk_id FROM chunk_tags ct JOIN tags reg ON reg.name = ct.tag_name
			WHERE coalesce(reg.alias_of, reg.name) = ANY(`+tagArray+`::text[])
			GROUP BY ct.chunk_id HAVING count(DISTINCT coalesce(reg.alias_of, reg.name)) = `+tagCount+`)`)
	}

	from := hitFrom
	if query != "" && !fuzzy {
		from += ` CROSS JOIN websearch_to_tsquery('english', unaccent($1)) qq`
	}
	where := ""
	if len(conds) != 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	sql := `SELECT ` + hitColumns + `, ` + rankExpr + ` ` + from + where +
		` ORDER BY ` + order + ` LIMIT ` + strconv.Itoa(limit)
	return r.fetchRanked(ctx, sql, args)
}

func (r *Repo) searchTickets(ctx context.Context, query string, tags []string, project string, limit int, fuzzy bool) ([]rankedHit, error) {
	conds := []string{`t.archived_at IS NULL`}
	args := make([]any, 0, 5)
	if query != "" {
		args = append(args, query)
	}
	addArg := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}

	var rankExpr, order string
	if query != "" && fuzzy {
		rankExpr = `similarity(t.title, $1)::float8`
		conds = append(conds, `similarity(t.title, $1) > 0.2`)
		order = rankExpr + ` DESC, t.updated_at DESC`
	} else if query != "" {
		rankExpr = `ts_rank_cd(t.search_tsv, qq, 32)::float8`
		conds = append(conds, `t.search_tsv @@ qq`)
		order = rankExpr + ` DESC, t.updated_at DESC`
	} else {
		rankExpr = `0::float8`
		order = `t.updated_at DESC`
	}

	if project != "" {
		conds = append(conds, `t.project_id = (SELECT project_id FROM projects WHERE name = `+addArg(project)+`)`)
	}
	if len(tags) != 0 {
		tagArray := addArg(tags)
		tagCount := addArg(len(tags))
		conds = append(conds, `t.ticket_id IN (SELECT tt.ticket_id FROM ticket_tags tt JOIN tags reg ON reg.name = tt.tag_name
			WHERE coalesce(reg.alias_of, reg.name) = ANY(`+tagArray+`::text[])
			GROUP BY tt.ticket_id HAVING count(DISTINCT coalesce(reg.alias_of, reg.name)) = `+tagCount+`)`)
	}

	from := ticketFrom
	if query != "" && !fuzzy {
		from += ` CROSS JOIN websearch_to_tsquery('english', unaccent($1)) qq`
	}
	sql := `SELECT ` + ticketColumns + `, ` + rankExpr + ` ` + from +
		` WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY ` + order + ` LIMIT ` + strconv.Itoa(limit)
	return r.fetchRanked(ctx, sql, args)
}

func (r *Repo) fetchRanked(ctx context.Context, sql string, args []any) ([]rankedHit, error) {
	rows, err := r.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]rankedHit, 0)
	for rows.Next() {
		row, err := scanRankedHit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func scanHit(rows pgx.Rows) (Hit, error) {
	var hit Hit
	err := rows.Scan(&hit.ID, &hit.FilePath, &hit.Kind, &hit.Heading, &hit.Preview, &hit.Tags, &hit.Date, &hit.Entity)
	return hit, err
}

func scanRankedHit(rows pgx.Rows) (rankedHit, error) {
	var row rankedHit
	err := rows.Scan(&row.hit.ID, &row.hit.FilePath, &row.hit.Kind, &row.hit.Heading, &row.hit.Preview,
		&row.hit.Tags, &row.hit.Date, &row.hit.Entity, &row.rank)
	return row, err
}

// Digest renders a compact, context-ready briefing of matching chunks.
func (r *Repo) Digest(ctx context.Context, params DigestParams) (string, error) {
	limit := params.Limit
	hits, err := r.search(ctx, SearchParams{
		Query:          params.Query,
		Project:        params.Project,
		Topic:          params.Topic,
		Kind:           params.Kind,
		Days:           params.Days,
		Limit:          limit * 2,
		IncludeTickets: true,
	}, "")
	if err != nil {
		return "", err
	}
	chunks := make([]Hit, 0, limit)
	for _, hit := range hits {
		if hit.Entity == "ticket" {
			continue
		}
		chunks = append(chunks, hit)
		if len(chunks) == limit {
			break
		}
	}
	ids := make([]int64, 0, len(chunks))
	for _, hit := range chunks {
		ids = append(ids, hit.ID)
	}
	r.recordSurfaces(ctx, ids, "digest")

	if len(chunks) == 0 {
		return "No matching chunks.", nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Digest (%d chunk(s)):\n\n", len(chunks))
	for _, hit := range chunks {
		fmt.Fprintf(&out, "## %s\n", hit.Heading)
		fmt.Fprintf(&out, "file: %s  kind: %s\n", hit.FilePath, hit.Kind)
		if len(hit.Tags) != 0 {
			out.WriteString("tags: ")
			for i, tag := range hit.Tags {
				if i != 0 {
					out.WriteByte(' ')
				}
				out.WriteByte('#')
				out.WriteString(tag)
			}
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "%s\n\n", hit.Preview)
	}
	return out.String(), nil
}

// Related ranks chunks by shared tags (weight 3), shared topics (weight 2),
// and heading trigram similarity, strongest first.
func (r *Repo) Related(ctx context.Context, chunkID int64, limit int) ([]Hit, error) {
	sql := `WITH src_tags AS (
	  SELECT tag_name FROM chunk_tags WHERE chunk_id = $1
	), src_topics AS (
	  SELECT topic_id FROM chunk_topics WHERE chunk_id = $1
	), src_heading AS (
	  SELECT heading FROM chunks WHERE chunk_id = $1
	),
	tag_overlap(chunk_id, tag_count) AS (
	  SELECT ct.chunk_id, count(*)::float8
	  FROM chunk_tags ct
	  JOIN src_tags st ON ct.tag_name = st.tag_name
	  WHERE ct.chunk_id <> $1
	  GROUP BY ct.chunk_id
	),
	topic_overlap(chunk_id, topic_count) AS (
	  SELECT ct.chunk_id, count(*)::float8
	  FROM chunk_topics ct
	  JOIN src_topics st ON ct.topic_id = st.topic_id
	  WHERE ct.chunk_id <> $1
	  GROUP BY ct.chunk_id
	),
	candidates AS (
	  SELECT DISTINCT chunk_id FROM chunk_tags WHERE tag_name IN (SELECT tag_name FROM src_tags)
	  UNION
	  SELECT DISTINCT chunk_id FROM chunk_topics WHERE topic_id IN (SELECT topic_id FROM src_topics)
	  UNION
	  SELECT chunk_id FROM chunks, src_heading
	  WHERE chunk_id <> $1 AND similarity(chunks.heading, src_heading.heading) > 0.15
	)
	SELECT ` + hitColumns + `,
	  COALESCE(tag_ov.tag_count, 0) * 3 +
	  COALESCE(tp.topic_count, 0) * 2 +
	  COALESCE(similarity(c.heading, src_heading.heading), 0)
	FROM chunks c
	JOIN chunk_home ch ON ch.chunk_id = c.chunk_id
	JOIN documents d ON d.document_id = ch.document_id
	JOIN candidates cand ON cand.chunk_id = c.chunk_id
	LEFT JOIN tag_overlap tag_ov ON tag_ov.chunk_id = c.chunk_id
	LEFT JOIN topic_overlap tp ON tp.chunk_id = c.chunk_id
	CROSS JOIN src_heading
	WHERE c.chunk_id <> $1
	ORDER BY
	  COALESCE(tag_ov.tag_count, 0) * 3 +
	  COALESCE(tp.topic_count, 0) * 2 +
	  COALESCE(similarity(c.heading, src_heading.heading), 0) DESC,
	  c.chunk_date DESC NULLS LAST
	LIMIT $2`

	rows, err := r.Pool.Query(ctx, sql, chunkID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := make([]Hit, 0)
	for rows.Next() {
		var hit Hit
		var score float64
		if err := rows.Scan(&hit.ID, &hit.FilePath, &hit.Kind, &hit.Heading, &hit.Preview,
			&hit.Tags, &hit.Date, &hit.Entity, &score); err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.ID)
	}
	r.recordSurfaces(ctx, ids, "related")
	return hits, nil
}

// Recent returns chunks whose chunk_date falls in the trailing number of days,
// most recent first. The repository default window is 7 days and cap is 50.
func (r *Repo) Recent(ctx context.Context, days int) ([]Hit, error) {
	limit := 50
	sql := `SELECT ` + hitColumns + ` ` + hitFrom +
		` WHERE c.chunk_date >= (current_date - $1::int) ORDER BY c.chunk_date DESC, d.file_path LIMIT ` + strconv.Itoa(limit)
	rows, err := r.Pool.Query(ctx, sql, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := make([]Hit, 0)
	for rows.Next() {
		hit, err := scanHit(rows)
		if err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// ReadChunk returns the complete body of one chunk. Reading is recorded as a
// separate "read" surface because it is stronger evidence than a search
// impression. A missing chunk is (nil, nil).
func (r *Repo) ReadChunk(ctx context.Context, chunkID int64) (*FullChunk, error) {
	var chunk FullChunk
	err := r.Pool.QueryRow(ctx,
		`SELECT c.chunk_id, d.file_path, c.kind, c.heading, c.body, c.summary, c.chunk_date
		 FROM chunks c `+chunkDocumentJoin+` WHERE c.chunk_id = $1`,
		chunkID,
	).Scan(&chunk.ID, &chunk.FilePath, &chunk.Kind, &chunk.Heading, &chunk.Body, &chunk.Summary, &chunk.Date)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.recordSurfaces(ctx, []int64{chunkID}, "read")
	chunk.Tags, err = r.TagsFor(ctx, chunkID)
	if err != nil {
		return nil, err
	}
	return &chunk, nil
}

// recordSurfaces appends one usage event per surfaced chunk. Usage telemetry
// must never take down the read path, so its error is deliberately swallowed,
// as in the Crystal implementation.
func (r *Repo) recordSurfaces(ctx context.Context, chunkIDs []int64, source string) {
	if len(chunkIDs) == 0 {
		return
	}
	_, _ = r.Pool.Exec(ctx,
		`INSERT INTO chunk_surfaces (chunk_id, source) SELECT unnest($1::bigint[]), $2::text`,
		chunkIDs, source,
	)
}
