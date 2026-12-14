package kb

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// exportDocument is the document row needed to re-render one markdown file.
type exportDocument struct {
	ID          int64
	FilePath    string
	Preamble    *string
	Frontmatter *string
}

type exportChunk struct {
	ID           int64
	Heading      string
	HeadingLevel int
	Body         string
	Tags         []string
}

// Export renders markdown documents from canonical Postgres rows under
// outRoot. With onlyDirty it renders the documents currently marked dirty and
// clears exactly those writable marks after a successful pass; otherwise it
// renders every writable document. The memory/ directory is read-only and is
// never written, matching the Crystal exporter.
func (r *Repo) Export(ctx context.Context, outRoot string, onlyDirty bool) (int, error) {
	docs, err := r.exportDocuments(ctx)
	if err != nil {
		return 0, err
	}

	var dirtyIDs []int64
	if onlyDirty {
		dirtyIDs, err = r.dirtyDocumentIDs(ctx)
		if err != nil {
			return 0, err
		}
		if len(dirtyIDs) == 0 {
			return 0, nil
		}
		dirty := make(map[int64]bool, len(dirtyIDs))
		for _, id := range dirtyIDs {
			dirty[id] = true
		}
		filtered := docs[:0]
		for _, doc := range docs {
			if dirty[doc.ID] {
				filtered = append(filtered, doc)
			}
		}
		docs = filtered
	}

	written := 0
	processedDirty := make([]int64, 0, len(docs))
	for _, doc := range docs {
		if exportReadOnly(doc.FilePath) {
			continue
		}
		rendered, err := r.renderDocument(ctx, doc)
		if err != nil {
			return written, err
		}
		dest, err := exportDestination(outRoot, doc.FilePath)
		if err != nil {
			return written, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return written, err
		}
		if err := writeAtomic(dest, rendered+"\n"); err != nil {
			return written, err
		}
		written++
		processedDirty = append(processedDirty, doc.ID)
	}

	if onlyDirty && len(processedDirty) != 0 {
		if err := r.clearDirty(ctx, processedDirty); err != nil {
			return written, err
		}
	}
	if !onlyDirty {
		changelogs, err := r.exportChangelogs(ctx, outRoot)
		if err != nil {
			return written, err
		}
		written += changelogs
	}
	return written, nil
}

// exportChangelogs renders changelog/<project>.md, the one export that is a
// pure projection rather than a document made of chunks. It belongs only to a
// full export: dirty-document sweeps mirror chunk edits and must not rewrite
// every git-derived project file after unrelated knowledge writes.
func (r *Repo) exportChangelogs(ctx context.Context, outRoot string) (int, error) {
	projects, err := r.changelogProjectNames(ctx)
	if err != nil {
		return 0, err
	}
	written := 0
	for _, project := range projects {
		entries, err := r.Changelog(ctx, project, "", "", "", 100000)
		if err != nil {
			return written, err
		}
		if len(entries) == 0 {
			continue
		}
		dir := filepath.Join(outRoot, "changelog")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return written, err
		}
		if err := writeAtomic(filepath.Join(dir, project+".md"), renderChangelog(project, entries)); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

func (r *Repo) changelogProjectNames(ctx context.Context) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT p.name FROM changelog c JOIN projects p ON p.project_id = c.project_id
		 GROUP BY p.name ORDER BY max(c.committed_at) DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStrings(rows)
}

// renderChangelog matches the Crystal exporter byte-for-byte: newest first,
// grouped by month, one conventional commit per line.
func renderChangelog(project string, entries []ChangelogEntry) string {
	counts := map[string]int{"feat": 0, "fix": 0, "perf": 0}
	for _, entry := range entries {
		counts[entry.Kind]++
	}
	var out strings.Builder
	out.WriteString("# " + project + " — changelog\n\n")
	out.WriteString("<!-- Generated from git history by kb-mcp. Postgres is canonical; the commits are. Do not edit by hand. -->\n\n")
	fmt.Fprintf(&out, "%d change(s): %d feat, %d fix, %d perf.\n", len(entries), counts["feat"], counts["fix"], counts["perf"])

	months := make([]string, 0)
	byMonth := make(map[string][]ChangelogEntry)
	for _, entry := range entries {
		month := entry.CommittedAt.Format("2006-01")
		if _, seen := byMonth[month]; !seen {
			months = append(months, month)
		}
		byMonth[month] = append(byMonth[month], entry)
	}
	for _, month := range months {
		out.WriteString("\n## " + month + "\n\n")
		for _, entry := range byMonth[month] {
			out.WriteString("- **" + entry.Label() + "** " + entry.CommittedAt.Format("2006-01-02"))
			out.WriteString(" `" + entry.ShortHash() + "` — " + entry.Subject + "\n")
		}
	}
	return out.String()
}

// exportDestination confines the database-controlled relative path to the
// export root. Rows normally come from typed writes, which validate their path
// segments, but the exporter is the last filesystem boundary and must not rely
// on every historical/imported row being benign.
func exportDestination(outRoot, filePath string) (string, error) {
	slashed := filepath.ToSlash(filePath)
	clean := path.Clean(slashed)
	if path.IsAbs(slashed) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("export path escapes KB root: %s", filePath)
	}
	return filepath.Join(outRoot, filepath.FromSlash(filePath)), nil
}

func exportReadOnly(filePath string) bool {
	directory := filePath
	if slash := strings.IndexByte(filePath, '/'); slash >= 0 {
		directory = filePath[:slash]
	}
	return directory == "memory"
}

func (r *Repo) exportDocuments(ctx context.Context) ([]exportDocument, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT document_id, file_path, preamble, frontmatter FROM documents ORDER BY file_path`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	docs := make([]exportDocument, 0)
	for rows.Next() {
		var doc exportDocument
		if err := rows.Scan(&doc.ID, &doc.FilePath, &doc.Preamble, &doc.Frontmatter); err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, rows.Err()
}

func (r *Repo) dirtyDocumentIDs(ctx context.Context) ([]int64, error) {
	rows, err := r.Pool.Query(ctx, `SELECT document_id FROM dirty_documents ORDER BY dirty_at`)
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

func (r *Repo) clearDirty(ctx context.Context, documentIDs []int64) error {
	if len(documentIDs) == 0 {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `DELETE FROM dirty_documents WHERE document_id = ANY($1)`, documentIDs)
	return err
}

// renderDocument emits optional raw YAML frontmatter, then the canonical
// preamble + heading/tags/body layout. Summary and TL;DR are reader metadata
// and deliberately never enter the markdown mirror.
func (r *Repo) renderDocument(ctx context.Context, doc exportDocument) (string, error) {
	chunks, err := r.chunksForExport(ctx, doc.ID)
	if err != nil {
		return "", err
	}
	body := renderExportChunks(chunks, doc.Preamble)
	if doc.Frontmatter != nil {
		return "---\n" + *doc.Frontmatter + "\n---\n\n" + body, nil
	}
	return body, nil
}

func (r *Repo) chunksForExport(ctx context.Context, documentID int64) ([]exportChunk, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT c.chunk_id, c.heading, c.heading_level, c.body
		 FROM chunks c JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 WHERE cp.document_id = $1 ORDER BY cp.position`,
		documentID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	chunks := make([]exportChunk, 0)
	for rows.Next() {
		var chunk exportChunk
		if err := rows.Scan(&chunk.ID, &chunk.Heading, &chunk.HeadingLevel, &chunk.Body); err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range chunks {
		chunks[i].Tags, err = r.TagsFor(ctx, chunks[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return chunks, nil
}

func renderExportChunks(chunks []exportChunk, preamble *string) string {
	var out strings.Builder
	if preamble != nil {
		stripped := strings.TrimSpace(*preamble)
		if stripped != "" {
			out.WriteString(stripped)
			out.WriteString("\n\n")
		}
	}
	for i, chunk := range chunks {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(strings.Repeat("#", chunk.HeadingLevel))
		out.WriteByte(' ')
		out.WriteString(chunk.Heading)
		out.WriteByte('\n')
		if len(chunk.Tags) != 0 {
			out.WriteString("tags: ")
			for j, tag := range chunk.Tags {
				if j != 0 {
					out.WriteByte(' ')
				}
				out.WriteByte('#')
				out.WriteString(tag)
			}
			out.WriteByte('\n')
		}
		body := StripBlankEdges(chunk.Body)
		if body != "" {
			out.WriteByte('\n')
			out.WriteString(body)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func writeAtomic(path, content string) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
