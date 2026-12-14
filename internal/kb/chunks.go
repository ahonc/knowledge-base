package kb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// SimilarHeading is a trigram-similar heading in the same kind. It is a
// warning signal for writers, not proof that two chunks are interchangeable.
type SimilarHeading struct {
	ID         int64
	Heading    string
	Similarity float64
}

// UpdateChunkInput is a partial chunk edit. Nil pointers and nil slices leave
// that aspect unchanged; a non-nil empty slice clears every tag/topic.
type UpdateChunkInput struct {
	Heading *string
	Body    *string
	Summary *string
	Tags    []string
	Topics  []string
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

// FindOrCreateDocument finds a document by its KB-relative path, creating an
// otherwise empty container row on first use.
func (r *Repo) FindOrCreateDocument(ctx context.Context, filePath, directory string, projectID *int64) (int64, error) {
	var id int64
	err := r.Pool.QueryRow(ctx, `SELECT document_id FROM documents WHERE file_path = $1`, filePath).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !isNoRows(err) {
		return 0, err
	}
	err = r.Pool.QueryRow(ctx,
		`INSERT INTO documents (file_path, directory, project_id) VALUES ($1, $2, $3) RETURNING document_id`,
		filePath, directory, nullableInt64(projectID),
	).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

// NextPosition is the first free placement position in a document.
func (r *Repo) NextPosition(ctx context.Context, documentID int64) (int, error) {
	var position int
	err := r.Pool.QueryRow(ctx,
		`SELECT coalesce(max(position) + 1, 0) FROM chunk_placements WHERE document_id = $1`,
		documentID,
	).Scan(&position)
	return position, err
}

// InsertChunk inserts one content chunk and places it in a document. Identical
// content is one global record: an existing row is reused, placed here, and its
// tags/topics are merged additively.
func (r *Repo) InsertChunk(ctx context.Context, documentID int64, kind string, position int, heading string, headingLevel int, body string, chunkDate *time.Time, summary *string, tags []string, topics []string) (int64, error) {
	if !Kinds[kind] {
		return 0, fmt.Errorf("invalid chunk kind: %s", kind)
	}

	headingSlug := Slugify(heading)
	contentHash := ContentHash(heading, body)
	tagsText := strings.Join(tags, " ")

	var existing int64
	err := r.Pool.QueryRow(ctx, `SELECT chunk_id FROM chunks WHERE content_hash = $1`, contentHash).Scan(&existing)
	if err == nil {
		if err := r.PlaceChunk(ctx, documentID, existing, position); err != nil {
			return 0, err
		}
		if len(tags) != 0 {
			if err := r.syncTags(ctx, existing, tags); err != nil {
				return 0, err
			}
		}
		if len(topics) != 0 {
			if err := r.syncTopics(ctx, existing, topics); err != nil {
				return 0, err
			}
		}
		if summary != nil {
			if err := r.updateSummary(ctx, existing, summary); err != nil {
				return 0, err
			}
		}
		return existing, nil
	}
	if !isNoRows(err) {
		return 0, err
	}

	var chunkID int64
	err = r.Pool.QueryRow(ctx,
		`INSERT INTO chunks
		 (kind, heading, heading_level, heading_slug, body, word_count, chunk_date, content_hash, summary, search_tsv)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9,
		   setweight(to_tsvector('english', unaccent($2)), 'A') ||
		   setweight(to_tsvector('english', unaccent($10)), 'B') ||
		   setweight(to_tsvector('english', unaccent(coalesce($9, ''))), 'C') ||
		   setweight(to_tsvector('english', unaccent($5)), 'D'))
		 RETURNING chunk_id`,
		kind, heading, headingLevel, headingSlug, body, WordCount(body), nullableTime(chunkDate), contentHash, nullableString(summary), tagsText,
	).Scan(&chunkID)
	if err != nil {
		return 0, err
	}
	if err := r.PlaceChunk(ctx, documentID, chunkID, position); err != nil {
		return 0, err
	}
	if err := r.syncTags(ctx, chunkID, tags); err != nil {
		return 0, err
	}
	if err := r.syncTopics(ctx, chunkID, topics); err != nil {
		return 0, err
	}
	return chunkID, nil
}

// PlaceChunk places a chunk into a document. Re-placing the same pair is a
// no-op; a new placement marks the document dirty for export.
func (r *Repo) PlaceChunk(ctx context.Context, documentID, chunkID int64, position int) error {
	var placed int64
	err := r.Pool.QueryRow(ctx,
		`INSERT INTO chunk_placements (document_id, chunk_id, position) VALUES ($1, $2, $3)
		 ON CONFLICT (document_id, chunk_id) DO NOTHING RETURNING document_id`,
		documentID, chunkID, position,
	).Scan(&placed)
	if isNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.markDirty(ctx, documentID)
}

// UnplaceChunk removes a chunk from one document while refusing to remove its
// last placement (which would trigger the database's orphan cleanup). If this
// is part of a move, place the chunk in its destination first.
func (r *Repo) UnplaceChunk(ctx context.Context, documentID, chunkID int64) (bool, error) {
	var others int
	if err := r.Pool.QueryRow(ctx,
		`SELECT count(*)::int FROM chunk_placements WHERE chunk_id = $1 AND document_id <> $2`,
		chunkID, documentID,
	).Scan(&others); err != nil {
		return false, err
	}
	if others == 0 {
		return false, nil
	}
	result, err := r.Pool.Exec(ctx,
		`DELETE FROM chunk_placements WHERE document_id = $1 AND chunk_id = $2`,
		documentID, chunkID,
	)
	if err != nil {
		return false, err
	}
	removed := result.RowsAffected() > 0
	if removed {
		if err := r.markDirty(ctx, documentID); err != nil {
			return false, err
		}
	}
	return removed, nil
}

// ChunkIDsForDocument returns a document's chunk ids in placement order.
func (r *Repo) ChunkIDsForDocument(ctx context.Context, documentID int64) ([]int64, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT chunk_id FROM chunk_placements WHERE document_id = $1 ORDER BY position`,
		documentID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ChunkIDByHeading finds a chunk in one document by the slug of the supplied
// heading. The boolean is false when no such placement exists.
func (r *Repo) ChunkIDByHeading(ctx context.Context, documentID int64, heading string) (int64, bool, error) {
	var id int64
	err := r.Pool.QueryRow(ctx,
		`SELECT c.chunk_id FROM chunks c JOIN chunk_placements p ON p.chunk_id = c.chunk_id
		 WHERE p.document_id = $1 AND c.heading_slug = $2 LIMIT 1`,
		documentID, Slugify(heading),
	).Scan(&id)
	if isNoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// SimilarHeadings returns the closest headings within a kind using the same
// 0.85 threshold and three-row cap as the Crystal write warning.
func (r *Repo) SimilarHeadings(ctx context.Context, kind, heading string) ([]SimilarHeading, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT chunk_id, heading, similarity(heading, $1)::float8 FROM chunks
		 WHERE kind = $2 AND similarity(heading, $1) >= $3
		 ORDER BY similarity(heading, $1) DESC LIMIT 3`,
		heading, kind, 0.85,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]SimilarHeading, 0)
	for rows.Next() {
		var hit SimilarHeading
		if err := rows.Scan(&hit.ID, &hit.Heading, &hit.Similarity); err != nil {
			return nil, err
		}
		out = append(out, hit)
	}
	return out, rows.Err()
}

// TagsFor returns a chunk's tags in alphabetical order.
func (r *Repo) TagsFor(ctx context.Context, chunkID int64) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT tag_name FROM chunk_tags WHERE chunk_id = $1 ORDER BY tag_name`,
		chunkID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStrings(rows)
}

// TopicsFor returns a chunk's topics in alphabetical order.
func (r *Repo) TopicsFor(ctx context.Context, chunkID int64) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT t.name FROM chunk_topics ct JOIN topics t ON t.topic_id = ct.topic_id
		 WHERE ct.chunk_id = $1 ORDER BY t.name`,
		chunkID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStrings(rows)
}

func scanStrings(rows pgx.Rows) ([]string, error) {
	out := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// TLDR returns reader-only bullets. The boolean is false for an unknown chunk;
// a true result can still carry an empty slice after the bullets were cleared.
func (r *Repo) TLDR(ctx context.Context, chunkID int64) ([]string, bool, error) {
	var bullets []string
	err := r.Pool.QueryRow(ctx, `SELECT tldr FROM chunks WHERE chunk_id = $1`, chunkID).Scan(&bullets)
	if isNoRows(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return bullets, true, nil
}

// UpdateTLDR replaces the reader-only bullets. Empty input clears them.
func (r *Repo) UpdateTLDR(ctx context.Context, chunkID int64, bullets []string) (bool, error) {
	if len(bullets) > TLDRMaxBullets {
		return false, fmt.Errorf("TL;DR accepts at most %d bullets.", TLDRMaxBullets)
	}
	cleaned := make([]string, 0, len(bullets))
	for _, bullet := range bullets {
		bullet = strings.TrimSpace(bullet)
		if bullet == "" {
			return false, errors.New("TL;DR bullets must be nonempty.")
		}
		if utf8.RuneCountInString(bullet) > TLDRMaxChars {
			return false, fmt.Errorf("TL;DR bullets must be at most %d characters.", TLDRMaxChars)
		}
		cleaned = append(cleaned, bullet)
	}
	result, err := r.Pool.Exec(ctx,
		`UPDATE chunks SET tldr = $1, updated_at = now() WHERE chunk_id = $2`,
		cleaned, chunkID,
	)
	if err != nil {
		return false, err
	}
	return result.RowsAffected() > 0, nil
}

// UpdateChunk applies a partial edit by surrogate id. Content edits rebuild
// the stored search vector and mark every placing document dirty. A content
// edit that would duplicate another chunk is rejected before the row changes.
func (r *Repo) UpdateChunk(ctx context.Context, chunkID int64, input UpdateChunkInput) (bool, error) {
	var exists bool
	if err := r.Pool.QueryRow(ctx,
		`SELECT exists(SELECT 1 FROM chunks WHERE chunk_id = $1)`, chunkID,
	).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}

	if input.Heading != nil {
		if err := r.markDirtyForChunk(ctx, chunkID); err != nil {
			return false, err
		}
		var currentBody string
		if err := r.Pool.QueryRow(ctx, `SELECT body FROM chunks WHERE chunk_id = $1`, chunkID).Scan(&currentBody); err != nil {
			return false, err
		}
		effectiveBody := currentBody
		if input.Body != nil {
			effectiveBody = *input.Body
		}
		renamedHash := ContentHash(*input.Heading, effectiveBody)
		if err := r.rejectDuplicateContent(ctx, renamedHash, chunkID); err != nil {
			return false, err
		}
		if _, err := r.Pool.Exec(ctx,
			`UPDATE chunks SET heading = $1,
			   heading_slug = CASE WHEN heading IS DISTINCT FROM $1 THEN $4 ELSE heading_slug END,
			   content_hash = $2, updated_at = now(),
			   search_tsv = setweight(to_tsvector('english', unaccent($1)), 'A') ||
			     setweight(to_tsvector('english', unaccent(coalesce((SELECT string_agg(tag_name, ' ') FROM chunk_tags WHERE chunk_id = $3), ''))), 'B') ||
			     setweight(to_tsvector('english', unaccent(coalesce(summary, ''))), 'C') ||
			     setweight(to_tsvector('english', unaccent(body)), 'D')
			 WHERE chunk_id = $3`,
			*input.Heading, renamedHash, chunkID, Slugify(*input.Heading),
		); err != nil {
			return false, err
		}
	}

	if input.Body != nil {
		if err := r.markDirtyForChunk(ctx, chunkID); err != nil {
			return false, err
		}
		var heading string
		if input.Heading != nil {
			heading = *input.Heading
		} else if err := r.Pool.QueryRow(ctx, `SELECT heading FROM chunks WHERE chunk_id = $1`, chunkID).Scan(&heading); err != nil {
			return false, err
		}

		newHash := ContentHash(heading, *input.Body)
		if err := r.rejectDuplicateContent(ctx, newHash, chunkID); err != nil {
			return false, err
		}

		var tagsText string
		if input.Tags != nil {
			tagsText = strings.Join(input.Tags, " ")
		} else {
			tags, err := r.TagsFor(ctx, chunkID)
			if err != nil {
				return false, err
			}
			tagsText = strings.Join(tags, " ")
		}

		var newSummary *string
		if input.Summary != nil {
			newSummary = input.Summary
		} else {
			var summary *string
			if err := r.Pool.QueryRow(ctx, `SELECT summary FROM chunks WHERE chunk_id = $1`, chunkID).Scan(&summary); err != nil {
				return false, err
			}
			newSummary = summary
		}

		if _, err := r.Pool.Exec(ctx,
			`UPDATE chunks SET body = $1, word_count = $2, content_hash = $3, summary = $4, updated_at = now(),
			   search_tsv = setweight(to_tsvector('english', unaccent($5)), 'A') ||
			     setweight(to_tsvector('english', unaccent($6)), 'B') ||
			     setweight(to_tsvector('english', unaccent(coalesce($4, ''))), 'C') ||
			     setweight(to_tsvector('english', unaccent($1)), 'D')
			 WHERE chunk_id = $7`,
			*input.Body, WordCount(*input.Body), newHash, nullableString(newSummary), heading, tagsText, chunkID,
		); err != nil {
			return false, err
		}
	} else if input.Summary != nil {
		if err := r.updateSummary(ctx, chunkID, input.Summary); err != nil {
			return false, err
		}
	}

	if input.Tags != nil {
		if _, err := r.Pool.Exec(ctx, `DELETE FROM chunk_tags WHERE chunk_id = $1`, chunkID); err != nil {
			return false, err
		}
		if err := r.syncTags(ctx, chunkID, input.Tags); err != nil {
			return false, err
		}
	}
	if input.Topics != nil {
		if _, err := r.Pool.Exec(ctx, `DELETE FROM chunk_topics WHERE chunk_id = $1`, chunkID); err != nil {
			return false, err
		}
		if err := r.syncTopics(ctx, chunkID, input.Topics); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (r *Repo) rejectDuplicateContent(ctx context.Context, contentHash string, excludeChunkID int64) error {
	var duplicate int64
	err := r.Pool.QueryRow(ctx,
		`SELECT chunk_id FROM chunks WHERE content_hash = $1 AND chunk_id <> $2`,
		contentHash, excludeChunkID,
	).Scan(&duplicate)
	if isNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return &DuplicateChunkError{Message: fmt.Sprintf("update would duplicate chunk %d (identical content already exists)", duplicate)}
}

// DeleteChunk deletes a chunk by id. Tags, topics and placements cascade in
// the schema; every document that placed it is first marked dirty.
func (r *Repo) DeleteChunk(ctx context.Context, chunkID int64) (bool, error) {
	if err := r.markDirtyForChunk(ctx, chunkID); err != nil {
		return false, err
	}
	var deleted int64
	err := r.Pool.QueryRow(ctx, `DELETE FROM chunks WHERE chunk_id = $1 RETURNING chunk_id`, chunkID).Scan(&deleted)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *Repo) updateSummary(ctx context.Context, chunkID int64, summary *string) error {
	_, err := r.Pool.Exec(ctx,
		`UPDATE chunks SET summary = $1, updated_at = now(),
		   search_tsv = setweight(to_tsvector('english', unaccent(heading)), 'A') ||
		     setweight(to_tsvector('english', unaccent(coalesce((SELECT string_agg(tag_name, ' ') FROM chunk_tags WHERE chunk_id = $2), ''))), 'B') ||
		     setweight(to_tsvector('english', unaccent(coalesce($1, ''))), 'C') ||
		     setweight(to_tsvector('english', unaccent(body)), 'D')
		 WHERE chunk_id = $2`,
		nullableString(summary), chunkID,
	)
	return err
}

func (r *Repo) syncTags(ctx context.Context, chunkID int64, tags []string) error {
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		if _, err := r.Pool.Exec(ctx, `INSERT INTO tags (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, tag); err != nil {
			return err
		}
		if _, err := r.Pool.Exec(ctx,
			`INSERT INTO chunk_tags (chunk_id, tag_name) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			chunkID, tag,
		); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) syncTopics(ctx context.Context, chunkID int64, topics []string) error {
	seen := make(map[string]bool, len(topics))
	for _, topic := range topics {
		if topic == "" || seen[topic] {
			continue
		}
		seen[topic] = true
		var topicID int64
		if err := r.Pool.QueryRow(ctx,
			`INSERT INTO topics (name) VALUES ($1)
			 ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING topic_id`,
			topic,
		).Scan(&topicID); err != nil {
			return err
		}
		if _, err := r.Pool.Exec(ctx,
			`INSERT INTO chunk_topics (chunk_id, topic_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			chunkID, topicID,
		); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) markDirty(ctx context.Context, documentID int64) error {
	_, err := r.Pool.Exec(ctx,
		`INSERT INTO dirty_documents (document_id) VALUES ($1) ON CONFLICT (document_id) DO NOTHING`,
		documentID,
	)
	return err
}

func (r *Repo) markDirtyForChunk(ctx context.Context, chunkID int64) error {
	_, err := r.Pool.Exec(ctx,
		`INSERT INTO dirty_documents (document_id)
		 SELECT document_id FROM chunk_placements WHERE chunk_id = $1
		 ON CONFLICT (document_id) DO NOTHING`,
		chunkID,
	)
	return err
}

func malformedTagSQL(column string) string {
	return fmt.Sprintf("(%[1]s LIKE '%% %%' OR %[1]s LIKE '#%%' OR %[1]s LIKE '%%\"%%' OR %[1]s LIKE '%%[%%' OR %[1]s LIKE '%%]%%' OR %[1]s LIKE '%%,%%')", column)
}

// CanonicalTagUsage lists every usable canonical tag with its chunk count,
// most-used first. Aliases and malformed registry rows are not reusable
// vocabulary and are excluded.
func (r *Repo) CanonicalTagUsage(ctx context.Context) ([]TagUsage, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT t.name, count(ct.chunk_id)::int AS uses
		   FROM tags t LEFT JOIN chunk_tags ct ON ct.tag_name = t.name
		  WHERE t.alias_of IS NULL AND NOT `+malformedTagSQL("t.name")+`
		  GROUP BY t.name ORDER BY uses DESC, t.name ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]TagUsage, 0)
	for rows.Next() {
		var row TagUsage
		if err := rows.Scan(&row.Name, &row.Uses); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// TagRows returns the registry as stored: canonical rows and aliases alike.
func (r *Repo) TagRows(ctx context.Context) ([]TagRow, error) {
	rows, err := r.Pool.Query(ctx, `SELECT name, alias_of, weight FROM tags ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]TagRow, 0)
	for rows.Next() {
		var row TagRow
		if err := rows.Scan(&row.Name, &row.AliasOf, &row.Weight); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
