package kb

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// --- curated search aliases -----------------------------------------------------

// cleanSearchAliases applies the storage invariant shared by asset_keywords and
// chunk_keywords: lowercase, trimmed, nonempty, de-duplicated aliases. Lookup
// can then stay a plain equality/prefix comparison with no query-time
// normalization. First occurrence wins so the caller's ordering is preserved.
func cleanSearchAliases(keywords []string) []string {
	seen := make(map[string]bool, len(keywords))
	cleaned := make([]string, 0, len(keywords))
	for _, keyword := range keywords {
		keyword = strings.ToLower(strings.TrimSpace(keyword))
		if keyword == "" || seen[keyword] {
			continue
		}
		seen[keyword] = true
		cleaned = append(cleaned, keyword)
	}
	return cleaned
}

func (r *Repo) extensionChunkExists(ctx context.Context, chunkID int64) (bool, error) {
	var exists bool
	err := r.Pool.QueryRow(ctx,
		`SELECT exists(SELECT 1 FROM chunks WHERE chunk_id = $1)`, chunkID,
	).Scan(&exists)
	return exists, err
}

// SetChunkKeywords replaces a note's curated search aliases. These are not
// tags: a tag groups a coherent result set, while an alias only has to find
// this one argument mid-conversation (often in another language or in the
// opponent's phrasing). Empty input clears the set. Unknown chunk:
// *NotFoundError.
func (r *Repo) SetChunkKeywords(ctx context.Context, chunkID int64, keywords []string) error {
	exists, err := r.extensionChunkExists(ctx, chunkID)
	if err != nil {
		return err
	}
	if !exists {
		return notFound("no chunk with id %d.", chunkID)
	}

	cleaned := cleanSearchAliases(keywords)
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("set chunk keywords tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM chunk_keywords WHERE chunk_id = $1`, chunkID); err != nil {
		return fmt.Errorf("clear chunk keywords: %w", err)
	}
	for _, keyword := range cleaned {
		if _, err := tx.Exec(ctx,
			`INSERT INTO chunk_keywords (chunk_id, keyword) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			chunkID, keyword); err != nil {
			return fmt.Errorf("insert chunk keyword %q: %w", keyword, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit chunk keywords: %w", err)
	}
	return nil
}

// ChunkKeywords lists a note's curated aliases in alphabetical order. Unknown
// chunk: *NotFoundError.
func (r *Repo) ChunkKeywords(ctx context.Context, chunkID int64) ([]string, error) {
	exists, err := r.extensionChunkExists(ctx, chunkID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, notFound("no chunk with id %d.", chunkID)
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT keyword FROM chunk_keywords WHERE chunk_id = $1 ORDER BY keyword`, chunkID)
	if err != nil {
		return nil, fmt.Errorf("chunk keywords: %w", err)
	}
	defer rows.Close()
	return scanStrings(rows)
}

// --- assets / the handbook arsenal ----------------------------------------------

// Asset is one binary on disk, identified in Postgres by its KB-relative path
// and fingerprinted by content. The bytes deliberately remain on disk: the row
// is a pointer plus provenance/curation metadata, never blob storage.
type Asset struct {
	AssetID   int64
	Path      string
	MD5       string
	Bytes     int64
	Title     *string
	SourceURL *string
}

// Label is the curated title when present, otherwise the filename.
func (a Asset) Label() string {
	if a.Title != nil {
		return *a.Title
	}
	return path.Base(a.Path)
}

// AssetHit is one handbook card. A rebuttal can be a graphic, a cited note,
// or both, so Asset and the chunk fields are independently nullable. The
// Summary field is intentionally a body preview for note cards: these notes
// are written answer-first while their one-word verdict summaries are not
// useful outside the search index.
type AssetHit struct {
	Asset    *Asset
	Keywords []string
	ChunkID  *int64
	Heading  *string
	Summary  *string
	FilePath *string
}

// Key is stable across merged search tiers and deduplicates the same card.
func (h AssetHit) Key() string {
	if h.Asset != nil {
		return fmt.Sprintf("a%d", h.Asset.AssetID)
	}
	if h.ChunkID != nil {
		return fmt.Sprintf("c%d", *h.ChunkID)
	}
	return "c0"
}

// Label prefers the graphic's title, then the note heading, then a filename.
func (h AssetHit) Label() string {
	if h.Asset != nil {
		return h.Asset.Label()
	}
	if h.Heading != nil {
		return *h.Heading
	}
	return "(untitled)"
}

const assetColumns = `a.asset_id, a.path, a.md5, a.bytes, a.title, a.source_url`

func scanAsset(row pgx.Row) (Asset, error) {
	var asset Asset
	err := row.Scan(&asset.AssetID, &asset.Path, &asset.MD5, &asset.Bytes, &asset.Title, &asset.SourceURL)
	return asset, err
}

// UpsertAsset records or refreshes one file, keyed by path. Title and source
// URL are nullable inputs: nil leaves hand-curated metadata untouched on a
// re-scan, while a non-nil value (including an empty string) is stored.
func (r *Repo) UpsertAsset(ctx context.Context, relPath, md5Hex string, bytes int64, title, sourceURL *string) (int64, error) {
	var id int64
	err := r.Pool.QueryRow(ctx,
		`INSERT INTO assets (path, md5, bytes, title, source_url) VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (path) DO UPDATE SET
		   md5 = EXCLUDED.md5,
		   bytes = EXCLUDED.bytes,
		   title = coalesce(EXCLUDED.title, assets.title),
		   source_url = coalesce(EXCLUDED.source_url, assets.source_url)
		 RETURNING asset_id`,
		relPath, md5Hex, bytes, nullableString(title), nullableString(sourceURL),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert asset %s: %w", relPath, err)
	}
	return id, nil
}

// AssetByPath returns nil, nil when the path has no recorded row.
func (r *Repo) AssetByPath(ctx context.Context, relPath string) (*Asset, error) {
	asset, err := scanAsset(r.Pool.QueryRow(ctx,
		`SELECT `+assetColumns+` FROM assets a WHERE a.path = $1`, relPath))
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("asset by path %s: %w", relPath, err)
	}
	return &asset, nil
}

// AssetsByMD5 is the duplicate-content lookup: every recorded location holding
// the same bytes, ordered deterministically by path.
func (r *Repo) AssetsByMD5(ctx context.Context, md5Hex string) ([]Asset, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT `+assetColumns+` FROM assets a WHERE a.md5 = $1 ORDER BY a.path`, md5Hex)
	if err != nil {
		return nil, fmt.Errorf("assets by md5: %w", err)
	}
	defer rows.Close()
	return scanAssetRows(rows)
}

func scanAssetRows(rows pgx.Rows) ([]Asset, error) {
	out := make([]Asset, 0)
	for rows.Next() {
		asset, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, asset)
	}
	return out, rows.Err()
}

func (r *Repo) assetExists(ctx context.Context, assetID int64) (bool, error) {
	var exists bool
	err := r.Pool.QueryRow(ctx,
		`SELECT exists(SELECT 1 FROM assets WHERE asset_id = $1)`, assetID,
	).Scan(&exists)
	return exists, err
}

// SetAssetKeywords replaces a graphic's alias set. Empty input clears it.
// Unknown asset: *NotFoundError.
func (r *Repo) SetAssetKeywords(ctx context.Context, assetID int64, keywords []string) error {
	exists, err := r.assetExists(ctx, assetID)
	if err != nil {
		return err
	}
	if !exists {
		return notFound("no asset with id %d", assetID)
	}

	cleaned := cleanSearchAliases(keywords)
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("set asset keywords tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM asset_keywords WHERE asset_id = $1`, assetID); err != nil {
		return fmt.Errorf("clear asset keywords: %w", err)
	}
	for _, keyword := range cleaned {
		if _, err := tx.Exec(ctx,
			`INSERT INTO asset_keywords (asset_id, keyword) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			assetID, keyword); err != nil {
			return fmt.Errorf("insert asset keyword %q: %w", keyword, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit asset keywords: %w", err)
	}
	return nil
}

// AssetKeywords lists a graphic's aliases in alphabetical order.
func (r *Repo) AssetKeywords(ctx context.Context, assetID int64) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT keyword FROM asset_keywords WHERE asset_id = $1 ORDER BY keyword`, assetID)
	if err != nil {
		return nil, fmt.Errorf("asset keywords: %w", err)
	}
	defer rows.Close()
	return scanStrings(rows)
}

// LinkAsset attaches a graphic to a note it illustrates. The relationship is
// many-to-many because one chart can answer several questions. Unknown asset
// or chunk: *NotFoundError.
func (r *Repo) LinkAsset(ctx context.Context, assetID, chunkID int64) error {
	exists, err := r.assetExists(ctx, assetID)
	if err != nil {
		return err
	}
	if !exists {
		return notFound("no asset with id %d", assetID)
	}
	exists, err = r.extensionChunkExists(ctx, chunkID)
	if err != nil {
		return err
	}
	if !exists {
		return notFound("no chunk with id %d.", chunkID)
	}
	if _, err := r.Pool.Exec(ctx,
		`INSERT INTO asset_placements (asset_id, chunk_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		assetID, chunkID); err != nil {
		return fmt.Errorf("link asset %d to chunk %d: %w", assetID, chunkID, err)
	}
	return nil
}

// validateAssetRelPath normalizes slash-separated KB-relative paths and
// rejects path traversal before the filesystem is involved. Even a traversal
// that would lexically land back inside the root (docs/../x) is refused: asset
// paths are identifiers in Postgres, not shell arguments to be resolved.
func validateAssetRelPath(relPath string) (string, error) {
	if relPath == "" {
		return "", invalid("asset path is required")
	}
	if strings.ContainsRune(relPath, '\x00') {
		return "", invalid("invalid asset path %q: NUL byte", relPath)
	}
	// KB paths are portable slash paths. Treating backslash as a separator here
	// is deliberate: it closes the Windows traversal spelling even when the
	// server itself runs on a Unix filesystem.
	slashed := strings.ReplaceAll(relPath, `\`, "/")
	if strings.HasPrefix(slashed, "/") || path.IsAbs(slashed) || filepath.IsAbs(filepath.FromSlash(slashed)) ||
		(len(slashed) >= 2 && slashed[1] == ':') {
		return "", invalid("invalid asset path %q: must be relative to the KB root", relPath)
	}
	for _, segment := range strings.Split(slashed, "/") {
		if segment == ".." {
			return "", invalid("invalid asset path %q: traversal outside the KB root is not allowed", relPath)
		}
	}
	cleaned := path.Clean(slashed)
	if cleaned == "." || cleaned == "" {
		return "", invalid("invalid asset path %q: must name a file", relPath)
	}
	return cleaned, nil
}

// secureAssetFilePath resolves relPath beneath kbRoot without allowing a
// symlink inside the KB to escape it. The file must exist and be regular.
func secureAssetFilePath(kbRoot, relPath string) (string, error) {
	if strings.TrimSpace(kbRoot) == "" {
		return "", invalid("KB root is required to fingerprint %s", relPath)
	}
	rootAbs, err := filepath.Abs(kbRoot)
	if err != nil {
		return "", fmt.Errorf("resolve KB root: %w", err)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", notFound("no asset recorded at %s, and no such file on disk.", relPath)
		}
		return "", fmt.Errorf("resolve KB root: %w", err)
	}

	candidate := filepath.Join(rootReal, filepath.FromSlash(relPath))
	fileReal, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			return "", notFound("no asset recorded at %s, and no such file on disk.", relPath)
		}
		return "", fmt.Errorf("resolve asset file %s: %w", relPath, err)
	}
	inside, err := filepath.Rel(rootReal, fileReal)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", invalid("invalid asset path %q: traversal outside the KB root is not allowed", relPath)
	}
	st, err := os.Stat(fileReal)
	if err != nil {
		if os.IsNotExist(err) {
			return "", notFound("no asset recorded at %s, and no such file on disk.", relPath)
		}
		return "", fmt.Errorf("stat asset file %s: %w", relPath, err)
	}
	if !st.Mode().IsRegular() {
		return "", notFound("no asset recorded at %s, and no such file on disk.", relPath)
	}
	return fileReal, nil
}

func fingerprintAssetFile(kbRoot, relPath string) (md5Hex string, bytes int64, err error) {
	absPath, err := secureAssetFilePath(kbRoot, relPath)
	if err != nil {
		return "", 0, err
	}
	file, err := os.Open(absPath)
	if err != nil {
		return "", 0, fmt.Errorf("open asset file %s: %w", relPath, err)
	}
	defer file.Close()

	h := md5.New()
	bytes, err = io.Copy(h, file)
	if err != nil {
		return "", 0, fmt.Errorf("fingerprint asset file %s: %w", relPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), bytes, nil
}

// AssetDescriptionInput is the explicit input to DescribeAsset. Title and
// SourceURL are pointers because omission must preserve hand-curated metadata
// while a present empty string is still a deliberate stored value. Keywords
// are already split by the caller; like the Crystal kb_asset tool, an empty
// slice leaves the existing aliases unchanged. ChunkID, when non-nil, links
// the graphic to the note it illustrates.
type AssetDescriptionInput struct {
	KBRoot    string
	Path      string
	Title     *string
	SourceURL *string
	Keywords  []string
	ChunkID   *int64
}

// AssetUpdateResult is the effective state after DescribeAsset, plus the data
// the MCP tool needs for its duplicate-content note.
type AssetUpdateResult struct {
	Asset      Asset
	Keywords   []string
	Duplicates []Asset
	Created    bool
}

// DescribeAsset is the repository half of kb_asset. It records a previously
// unseen file by fingerprinting it beneath kbRoot, refreshes optional title /
// source URL metadata, optionally replaces aliases, and optionally links the
// asset to a chunk it illustrates.
//
// Path handling is explicit and defensive: input.Path must be a portable
// relative slash path, must contain no traversal segment, and (when
// fingerprinting is needed) must resolve to a regular file inside input.KBRoot
// even after symlinks are evaluated. Unknown chunk_id: *NotFoundError. Missing
// file or traversal: *NotFoundError / *InvalidInputError.
func (r *Repo) DescribeAsset(ctx context.Context, input AssetDescriptionInput) (*AssetUpdateResult, error) {
	cleanPath, err := validateAssetRelPath(input.Path)
	if err != nil {
		return nil, err
	}

	asset, err := r.AssetByPath(ctx, cleanPath)
	if err != nil {
		return nil, err
	}
	created := false
	if asset == nil {
		md5Hex, bytes, err := fingerprintAssetFile(input.KBRoot, cleanPath)
		if err != nil {
			return nil, err
		}
		if _, err := r.UpsertAsset(ctx, cleanPath, md5Hex, bytes, nil, nil); err != nil {
			return nil, err
		}
		asset, err = r.AssetByPath(ctx, cleanPath)
		if err != nil {
			return nil, err
		}
		if asset == nil {
			return nil, fmt.Errorf("could not record %s", cleanPath)
		}
		created = true
	}

	// For an existing row the stored fingerprint is authoritative. The Crystal
	// tool deliberately does not rescan the file here: kb_asset is curation,
	// while drift detection belongs to the audit surface.
	if _, err := r.UpsertAsset(ctx, asset.Path, asset.MD5, asset.Bytes, input.Title, input.SourceURL); err != nil {
		return nil, err
	}
	if len(input.Keywords) != 0 {
		if err := r.SetAssetKeywords(ctx, asset.AssetID, input.Keywords); err != nil {
			return nil, err
		}
	}
	if input.ChunkID != nil {
		if err := r.LinkAsset(ctx, asset.AssetID, *input.ChunkID); err != nil {
			return nil, err
		}
	}

	effective, err := r.AssetByPath(ctx, asset.Path)
	if err != nil {
		return nil, err
	}
	if effective == nil {
		return nil, fmt.Errorf("could not reload %s", asset.Path)
	}
	effectiveKeywords, err := r.AssetKeywords(ctx, asset.AssetID)
	if err != nil {
		return nil, err
	}
	sameContent, err := r.AssetsByMD5(ctx, asset.MD5)
	if err != nil {
		return nil, err
	}
	duplicates := make([]Asset, 0, len(sameContent))
	for _, duplicate := range sameContent {
		if duplicate.Path != asset.Path {
			duplicates = append(duplicates, duplicate)
		}
	}
	return &AssetUpdateResult{
		Asset:      *effective,
		Keywords:   effectiveKeywords,
		Duplicates: duplicates,
		Created:    created,
	}, nil
}

// HandbookItems returns every card on a topic page in two passes mirroring the
// two ways a rebuttal can exist:
//
//  1. notes filed under docs/<project>/, each with whichever graphic
//     illustrates it (nil for citation-based rebuttals);
//  2. orphan graphics in that directory referenced by no note anywhere.
//
// The orphan test is deliberately global rather than project-scoped: the
// directory a file sits in is not necessarily the topic whose notes use it.
func (r *Repo) HandbookItems(ctx context.Context, project string) ([]AssetHit, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT DISTINCT ON (c.chunk_id) c.chunk_id, c.heading, left(c.body, 400), d.file_path,
		   a.asset_id, a.path, a.md5, a.bytes, a.title, a.source_url,
		   coalesce((SELECT array_agg(k.keyword ORDER BY k.keyword)
		             FROM asset_keywords k WHERE k.asset_id = a.asset_id), ARRAY[]::text[])
		   || coalesce((SELECT array_agg(ck.keyword ORDER BY ck.keyword)
		             FROM chunk_keywords ck WHERE ck.chunk_id = c.chunk_id), ARRAY[]::text[])
		 FROM chunks c
		 JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id
		 LEFT JOIN asset_placements ap ON ap.chunk_id = c.chunk_id
		 LEFT JOIN assets a ON a.asset_id = ap.asset_id
		 WHERE d.file_path LIKE 'docs/' || $1 || '/%' AND d.file_path NOT LIKE '%/index.md'
		 ORDER BY c.chunk_id, a.asset_id`, project)
	if err != nil {
		return nil, fmt.Errorf("handbook notes %s: %w", project, err)
	}
	defer rows.Close()

	hits := make([]AssetHit, 0)
	for rows.Next() {
		var chunkID int64
		var heading, preview, filePath string
		var assetID *int64
		var assetPath, md5Hex, title, sourceURL *string
		var bytes *int64
		var keywords []string
		if err := rows.Scan(&chunkID, &heading, &preview, &filePath,
			&assetID, &assetPath, &md5Hex, &bytes, &title, &sourceURL, &keywords); err != nil {
			return nil, fmt.Errorf("handbook notes %s: %w", project, err)
		}
		var asset *Asset
		if assetID != nil && assetPath != nil && md5Hex != nil && bytes != nil {
			asset = &Asset{
				AssetID: *assetID, Path: *assetPath, MD5: *md5Hex, Bytes: *bytes,
				Title: title, SourceURL: sourceURL,
			}
		}
		chunk := chunkID
		hits = append(hits, AssetHit{
			Asset: asset, Keywords: keywords,
			ChunkID: &chunk, Heading: &heading, Summary: &preview, FilePath: &filePath,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("handbook notes %s: %w", project, err)
	}

	orphanRows, err := r.Pool.Query(ctx,
		`SELECT `+assetColumns+`,
		   coalesce((SELECT array_agg(k.keyword ORDER BY k.keyword)
		             FROM asset_keywords k WHERE k.asset_id = a.asset_id), ARRAY[]::text[])
		 FROM assets a WHERE a.path LIKE 'docs/' || $1 || '/%'
		   AND NOT EXISTS (SELECT 1 FROM asset_placements ap WHERE ap.asset_id = a.asset_id)
		 ORDER BY a.path`, project)
	if err != nil {
		return nil, fmt.Errorf("handbook orphan assets %s: %w", project, err)
	}
	defer orphanRows.Close()
	for orphanRows.Next() {
		var asset Asset
		var keywords []string
		if err := orphanRows.Scan(&asset.AssetID, &asset.Path, &asset.MD5, &asset.Bytes,
			&asset.Title, &asset.SourceURL, &keywords); err != nil {
			return nil, fmt.Errorf("handbook orphan assets %s: %w", project, err)
		}
		hits = append(hits, AssetHit{Asset: &asset, Keywords: keywords})
	}
	if err := orphanRows.Err(); err != nil {
		return nil, fmt.Errorf("handbook orphan assets %s: %w", project, err)
	}

	sort.SliceStable(hits, func(i, j int) bool {
		return strings.ToLower(hits[i].Label()) < strings.ToLower(hits[j].Label())
	})
	return hits, nil
}

// aliasMatchLen is the strength of a curated alias's claim on a query, as the
// alias length in characters (0 for no match). Multi-word aliases match as
// substrings in either direction so a whole typed sentence can contain the
// alias. Single words require a word boundary and use prefix comparison in
// both directions: enough for inflection ("spalinowych" / "spalinowy") without
// absurd fragments such as "uk" inside "naukowców".
func aliasMatchLen(query string, queryWords []string, keyword string) int {
	if keyword == "" {
		return 0
	}
	keywordLen := utf8.RuneCountInString(keyword)
	if strings.Contains(keyword, " ") {
		if strings.Contains(query, keyword) || strings.Contains(keyword, query) {
			return keywordLen
		}
		return 0
	}
	for _, word := range queryWords {
		if strings.HasPrefix(word, keyword) ||
			(utf8.RuneCountInString(word) >= 3 && strings.HasPrefix(keyword, word)) {
			return keywordLen
		}
	}
	return 0
}

// SearchHandbook performs smart lookup within one topic. Curated aliases are
// the first tier; corpus full-text search over the notes is the second. The
// tiers are merged rather than exclusive because a topic can be all charts,
// all prose, or a mixture. The returned tier is "all", "keyword", "text", or
// "mixed" so missing aliases remain visible instead of being hidden behind a
// successful text match.
func (r *Repo) SearchHandbook(ctx context.Context, project, query string) ([]AssetHit, string, error) {
	all, err := r.HandbookItems(ctx, project)
	if err != nil {
		return nil, "", err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return all, "all", nil
	}
	queryWords := strings.Fields(q)

	type scoredHit struct {
		hit   AssetHit
		score int
	}
	scored := make([]scoredHit, 0, len(all))
	for _, hit := range all {
		best := 0
		for _, keyword := range hit.Keywords {
			if score := aliasMatchLen(q, queryWords, keyword); score > best {
				best = score
			}
		}
		// Titles and filenames are weaker evidence than a curated alias, so they
		// score below every real alias rather than tying with a one-character one.
		if best == 0 && strings.Contains(strings.ToLower(hit.Label()), q) {
			best = 1
		}
		if best == 0 && hit.Asset != nil && strings.Contains(strings.ToLower(path.Base(hit.Asset.Path)), q) {
			best = 1
		}
		if best != 0 {
			scored = append(scored, scoredHit{hit: hit, score: best})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
	keywordHits := make([]AssetHit, 0, len(scored))
	keywordKeys := make(map[string]bool, len(scored))
	for _, row := range scored {
		keywordHits = append(keywordHits, row.hit)
		keywordKeys[row.hit.Key()] = true
	}

	// Reuse the corpus FTS rather than inventing a second index, but do not
	// record these hits as search surfaces: this is an internal second tier of a
	// handbook lookup, not the user's final selection. Tickets are excluded:
	// they can never be handbook cards, and their ids share no namespace with
	// chunk ids even though both are carried in Hit.ID.
	textSearch, err := r.search(ctx, SearchParams{
		Query: query, Project: project, Limit: 40,
	}, "")
	if err != nil {
		return nil, "", err
	}
	chunkIDs := make(map[int64]bool, len(textSearch))
	for _, hit := range textSearch {
		chunkIDs[hit.ID] = true
	}
	textHits := make([]AssetHit, 0)
	for _, hit := range all {
		if hit.ChunkID != nil && chunkIDs[*hit.ChunkID] {
			textHits = append(textHits, hit)
		}
	}

	seen := make(map[string]bool, len(keywordHits)+len(textHits))
	merged := make([]AssetHit, 0, len(keywordHits)+len(textHits))
	for _, hit := range append(keywordHits, textHits...) {
		key := hit.Key()
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, hit)
	}

	freshText := 0
	for _, hit := range textHits {
		if !keywordKeys[hit.Key()] {
			freshText++
		}
	}
	tier := "text"
	if len(keywordHits) != 0 {
		if freshText == 0 {
			tier = "keyword"
		} else {
			tier = "mixed"
		}
	}
	return merged, tier, nil
}

// --- project merge --------------------------------------------------------------

// MergeRenumbering is one ticket's old and new per-project number. Items share
// the same counter series and are moved too, but the Crystal report exposes
// only ticket renumbering because item refs are capture-tier working noise.
type MergeRenumbering struct {
	OldNumber int32
	NewNumber int32
}

// MergeReport describes a project merge, whether dry-run or executed.
type MergeReport struct {
	Keep      string
	Drop      string
	Documents int
	Tickets   int
	Items     int
	TimeLogs  int
	// Ticket renumbering, in original numerical order: drop-N becomes keep-M.
	Renumbered []MergeRenumbering
	Executed   bool
}

func countMergeRows(row pgx.Row) (int, error) {
	var count int
	if err := row.Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// MergeProjects merges project drop into keep. Documents, tickets, items and
// time logs are repointed; drop's project row is deleted. Ticket and item
// numbers continue keep's shared counter series because UNIQUE(project_id,
// number) means the moved rows cannot keep their old numbers. The move parks
// numbers negative inside one transaction, so transient collisions with either
// project's existing rows are impossible. Keep inherits drop's domain only
// when it has none.
//
// With dryRun the report is computed without mutating anything. The two-gate
// confirmation phrasing belongs to the MCP layer; this method is the complete
// execution primitive. Unknown project: *NotFoundError; merging a project into
// itself: *InvalidInputError.
func (r *Repo) MergeProjects(ctx context.Context, keep, drop string, dryRun bool) (MergeReport, error) {
	keepID, found, err := r.ProjectID(ctx, keep)
	if err != nil {
		return MergeReport{}, err
	}
	if !found {
		return MergeReport{}, notFound("unknown project: %s", keep)
	}
	dropID, found, err := r.ProjectID(ctx, drop)
	if err != nil {
		return MergeReport{}, err
	}
	if !found {
		return MergeReport{}, notFound("unknown project: %s", drop)
	}
	if keepID == dropID {
		return MergeReport{}, invalid("cannot merge a project into itself")
	}

	report := MergeReport{Keep: keep, Drop: drop}
	if report.Documents, err = countMergeRows(r.Pool.QueryRow(ctx,
		`SELECT count(*)::int FROM documents WHERE project_id = $1`, dropID)); err != nil {
		return MergeReport{}, fmt.Errorf("count merge documents: %w", err)
	}
	if report.Tickets, err = countMergeRows(r.Pool.QueryRow(ctx,
		`SELECT count(*)::int FROM tickets WHERE project_id = $1`, dropID)); err != nil {
		return MergeReport{}, fmt.Errorf("count merge tickets: %w", err)
	}
	if report.Items, err = countMergeRows(r.Pool.QueryRow(ctx,
		`SELECT count(*)::int FROM items WHERE project_id = $1`, dropID)); err != nil {
		return MergeReport{}, fmt.Errorf("count merge items: %w", err)
	}
	// Older time log rows may have only the textual project column; newer ones
	// carry project_id. Counting either shape is deliberate compatibility.
	if report.TimeLogs, err = countMergeRows(r.Pool.QueryRow(ctx,
		`SELECT count(*)::int FROM time_logs WHERE project_id = $1 OR project = $2`, dropID, drop)); err != nil {
		return MergeReport{}, fmt.Errorf("count merge time logs: %w", err)
	}

	var keepCounter int32
	err = r.Pool.QueryRow(ctx,
		`SELECT last_number FROM ticket_counters WHERE project_id = $1`, keepID).Scan(&keepCounter)
	if err != nil && !isNoRows(err) {
		return MergeReport{}, fmt.Errorf("read keep ticket counter: %w", err)
	}
	numberRows, err := r.Pool.Query(ctx,
		`SELECT number FROM tickets WHERE project_id = $1 ORDER BY number`, dropID)
	if err != nil {
		return MergeReport{}, fmt.Errorf("read drop ticket numbers: %w", err)
	}
	oldNumbers := make([]int32, 0, report.Tickets)
	for numberRows.Next() {
		var number int32
		if err := numberRows.Scan(&number); err != nil {
			numberRows.Close()
			return MergeReport{}, fmt.Errorf("read drop ticket numbers: %w", err)
		}
		oldNumbers = append(oldNumbers, number)
	}
	numberRows.Close()
	if err := numberRows.Err(); err != nil {
		return MergeReport{}, fmt.Errorf("read drop ticket numbers: %w", err)
	}
	report.Renumbered = make([]MergeRenumbering, len(oldNumbers))
	for i, oldNumber := range oldNumbers {
		report.Renumbered[i] = MergeRenumbering{
			OldNumber: oldNumber,
			NewNumber: keepCounter + int32(i) + 1,
		}
	}
	if dryRun {
		return report, nil
	}

	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return MergeReport{}, fmt.Errorf("merge projects tx: %w", err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string, args ...any) error {
		_, err := tx.Exec(ctx, query, args...)
		return err
	}
	if err := exec(`UPDATE documents SET project_id = $1 WHERE project_id = $2`, keepID, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("merge documents: %w", err)
	}
	if err := exec(`UPDATE time_logs SET project_id = $1 WHERE project_id = $2`, keepID, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("merge time log project ids: %w", err)
	}
	if err := exec(`UPDATE time_logs SET project = $1 WHERE project = $2`, keep, drop); err != nil {
		return MergeReport{}, fmt.Errorf("merge time log project names: %w", err)
	}

	// Numbers are first parked negative, then moved, then assigned finals in
	// original order. The intermediate negative ordering is the reverse of the
	// positive ordering, so ORDER BY number DESC reproduces ascending old refs.
	if err := exec(`UPDATE tickets SET number = -number WHERE project_id = $1`, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("park merged ticket numbers: %w", err)
	}
	if err := exec(`UPDATE tickets SET project_id = $1 WHERE project_id = $2`, keepID, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("move merged tickets: %w", err)
	}
	if err := exec(
		`UPDATE tickets t SET number = sub.new_number FROM (
		   SELECT ticket_id, ($1::int + row_number() OVER (ORDER BY number DESC))::int AS new_number
		   FROM tickets WHERE project_id = $2 AND number < 0
		 ) sub
		 WHERE t.ticket_id = sub.ticket_id`, keepCounter, keepID); err != nil {
		return MergeReport{}, fmt.Errorf("renumber merged tickets: %w", err)
	}

	// Items continue the same shared series above the tickets just moved. This
	// preserves the invariant that promoting an item never has to rename its ref.
	if err := exec(`UPDATE items SET number = -number WHERE project_id = $1`, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("park merged item numbers: %w", err)
	}
	if err := exec(`UPDATE items SET project_id = $1 WHERE project_id = $2`, keepID, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("move merged items: %w", err)
	}
	if err := exec(
		`UPDATE items i SET number = sub.new_number FROM (
		   SELECT item_id, ($1::int + row_number() OVER (ORDER BY number DESC))::int AS new_number
		   FROM items WHERE project_id = $2 AND number < 0
		 ) sub
		 WHERE i.item_id = sub.item_id`, keepCounter+int32(report.Tickets), keepID); err != nil {
		return MergeReport{}, fmt.Errorf("renumber merged items: %w", err)
	}

	if err := exec(
		`INSERT INTO ticket_counters (project_id, last_number) VALUES ($1, $2)
		 ON CONFLICT (project_id) DO UPDATE SET last_number = $2`,
		keepID, keepCounter+int32(report.Tickets)+int32(report.Items)); err != nil {
		return MergeReport{}, fmt.Errorf("advance merged ticket counter: %w", err)
	}
	if err := exec(
		`UPDATE projects SET domain_id = (SELECT domain_id FROM projects WHERE project_id = $2)
		 WHERE project_id = $1 AND domain_id IS NULL`, keepID, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("inherit merged project domain: %w", err)
	}
	if err := exec(`DELETE FROM projects WHERE project_id = $1`, dropID); err != nil {
		return MergeReport{}, fmt.Errorf("delete merged project: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return MergeReport{}, fmt.Errorf("commit project merge: %w", err)
	}
	report.Executed = true
	return report, nil
}
