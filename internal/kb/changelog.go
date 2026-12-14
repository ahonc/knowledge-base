package kb

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// --- changelog (git-derived, per project) -----------------------------------------
//
// The repos are the source of truth here — the `changelog` table is only a
// projection of them, keyed by (project, commit hash). That makes every scan
// idempotent: re-running it inserts the commits made since last time and does
// nothing else. Nothing is ever deleted, so a rewritten history leaves its old
// rows behind rather than silently mutating the record.
//
// Only conventional-commit types feat/fix/perf are recorded. Everything else
// (docs/test/chore/refactor/style/build/ci and free-form subjects) is skipped:
// the changelog answers "what changed for someone using this", not "what
// happened in the repo" — git already answers that.

// ChangelogEntry is one conventional commit worth listing.
type ChangelogEntry struct {
	Project     string
	CommitHash  string
	CommittedAt time.Time
	Kind        string  // feat | fix | perf
	Breaking    bool    // the `!` in `feat(x)!: …`
	Scope       *string // the `(x)` in `feat(x): …`
	Subject     string
	Author      *string
}

// ShortHash abbreviates the way git itself does.
func (e ChangelogEntry) ShortHash() string {
	if len(e.CommitHash) < 7 {
		return e.CommitHash
	}
	return e.CommitHash[:7]
}

// Label is the conventional-commit prefix reassembled: "feat(scope)!".
func (e ChangelogEntry) Label() string {
	var sb strings.Builder
	sb.WriteString(e.Kind)
	if e.Scope != nil {
		sb.WriteString("(" + *e.Scope + ")")
	}
	if e.Breaking {
		sb.WriteString("!")
	}
	return sb.String()
}

// Changelog returns changelog entries, newest first. All filters are
// optional: project/kind empty = no filter; since/until are YYYY-MM-DD dates
// (empty = unbounded, malformed = *ValidationError). limit <= 0 means 100.
func (r *Repo) Changelog(ctx context.Context, project, since, until, kind string, limit int) ([]ChangelogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	var conds []string
	var args []any
	add := func(v any, cond string) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if project != "" {
		add(project, "p.name = $%d")
	}
	if since != "" {
		// Crystal's parse_date rescues malformed input to nil, which disables
		// the filter instead of rejecting the whole read-only changelog call.
		if t, err := time.Parse("2006-01-02", since); err == nil {
			add(t, "c.committed_at >= $%d")
		}
	}
	if until != "" {
		if t, err := time.Parse("2006-01-02", until); err == nil {
			add(t, "c.committed_at < $%d")
		}
	}
	if kind != "" {
		add(kind, "c.kind = $%d")
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ") + " "
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT p.name, c.commit_hash, c.committed_at, c.kind, c.breaking, c.scope, c.subject, c.author
		 FROM changelog c JOIN projects p ON p.project_id = c.project_id
		 `+where+`ORDER BY c.committed_at DESC, c.entry_id DESC LIMIT `+fmt.Sprint(limit),
		args...)
	if err != nil {
		return nil, fmt.Errorf("changelog: %w", err)
	}
	defer rows.Close()
	out := []ChangelogEntry{}
	for rows.Next() {
		var e ChangelogEntry
		if err := rows.Scan(&e.Project, &e.CommitHash, &e.CommittedAt, &e.Kind, &e.Breaking, &e.Scope, &e.Subject, &e.Author); err != nil {
			return nil, fmt.Errorf("changelog: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// insertChangelog records scanned commits, skipping ones already present.
// Returns how many rows were new — re-scanning an unchanged repo returns 0.
func (r *Repo) insertChangelog(ctx context.Context, projectID int64, entries []ChangelogEntry) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	// A scan of an unchanged repo is common at session close. Skip all
	// redundant INSERT round trips before opening a transaction. Only the
	// incoming hashes are looked up, so the check stays proportional to the
	// scan rather than to the project's whole history.
	hashes := make([]string, len(entries))
	for i, e := range entries {
		hashes[i] = e.CommitHash
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT commit_hash FROM changelog WHERE project_id = $1 AND commit_hash = ANY($2)`,
		projectID, hashes)
	if err != nil {
		return 0, fmt.Errorf("changelog known hashes: %w", err)
	}
	known := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return 0, fmt.Errorf("changelog known hashes: %w", err)
		}
		known[h] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("changelog known hashes: %w", err)
	}

	hasNew := false
	for _, e := range entries {
		if !known[e.CommitHash] {
			hasNew = true
			break
		}
	}
	if !hasNew {
		return 0, nil
	}

	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("insert changelog tx: %w", err)
	}
	defer tx.Rollback(ctx)
	inserted := 0
	for _, e := range entries {
		if known[e.CommitHash] {
			continue
		}
		var id int64
		err := tx.QueryRow(ctx,
			`INSERT INTO changelog
			   (project_id, commit_hash, committed_at, kind, breaking, scope, subject, author)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			 ON CONFLICT (project_id, commit_hash) DO NOTHING
			 RETURNING entry_id`,
			projectID, e.CommitHash, e.CommittedAt, e.Kind, e.Breaking, e.Scope, e.Subject, e.Author).Scan(&id)
		if err != nil && !isNoRows(err) {
			return 0, fmt.Errorf("insert changelog %s: %w", e.ShortHash(), err)
		}
		if err == nil {
			inserted++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit changelog: %w", err)
	}
	return inserted, nil
}

type projectRepoRow struct {
	id       int64
	name     string
	repoPath *string
}

// projectsWithRepoPaths lists every project the scanner could look at: name
// plus its recorded repo path (nil until a scan matches one).
func (r *Repo) projectsWithRepoPaths(ctx context.Context) ([]projectRepoRow, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT project_id, name, repo_path FROM projects ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("projects with repo paths: %w", err)
	}
	defer rows.Close()
	var out []projectRepoRow
	for rows.Next() {
		var row projectRepoRow
		if err := rows.Scan(&row.id, &row.name, &row.repoPath); err != nil {
			return nil, fmt.Errorf("projects with repo paths: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// setRepoPath records where a project's git repo lives. Nil clears it.
func (r *Repo) setRepoPath(ctx context.Context, projectID int64, path *string) error {
	if _, err := r.Pool.Exec(ctx,
		`UPDATE projects SET repo_path = $2, updated_at = now() WHERE project_id = $1`,
		projectID, path); err != nil {
		return fmt.Errorf("set repo path: %w", err)
	}
	return nil
}

// --- the scanner -----------------------------------------------------------------

// changelogKinds are the conventional-commit types that count as entries.
var changelogSubjectRE = regexp.MustCompile(`^(feat|fix|perf)(?:\(([^)]*)\))?(!)?:\s*(.+)$`)

// How deep under a root a repo may sit. The layout is <root>/<domain>/<repo>,
// so 2 would do; 3 leaves room for one more nesting level without a rescan of
// the whole tree becoming expensive.
const changelogMaxDepth = 3

// Directory names never worth walking into.
var changelogSkipDirs = map[string]bool{
	"node_modules": true, "vendor": true, ".git": true, "target": true,
	"build": true, "dist": true, "lib": true, "deps": true, "_build": true,
}

// ChangelogScanResult is what one project's scan did.
type ChangelogScanResult struct {
	Project  string
	RepoPath string // empty when no repo was found
	Commits  int    // conventional commits seen in git log
	Inserted int    // of those, how many were new to the table
}

func (res ChangelogScanResult) String() string {
	if res.RepoPath != "" {
		return fmt.Sprintf("%s: %d new / %d matching commits (%s)",
			res.Project, res.Inserted, res.Commits, res.RepoPath)
	}
	return res.Project + ": no repo found"
}

// ChangelogDefaultRoots are the roots searched for repos: $LLM_ROOT (or
// ~/projects/llm) unless overridden. The Crystal original reads the same
// environment, so root discovery is identical across both implementations.
func ChangelogDefaultRoots() []string {
	if root := os.Getenv("LLM_ROOT"); root != "" {
		return []string{root}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, "projects", "llm")}
}

type changelogScanner struct {
	repo       *Repo
	roots      []string
	discovered map[string]string // normalized name => repo path, built once per scan
	walked     bool
}

// ScanChangelog refreshes the changelog from git and returns the human-facing
// report the kb_changelog_scan tool prints. With a project name it scans just
// that project (repoPath, when given, is remembered for future scans and is
// the only way repos outside the scan roots are ever found again). With an
// empty project it scans every KB project that resolves to a git repo.
//
// A scan is idempotent: only conventional feat/fix/perf commits not yet in
// the table are inserted; re-scanning an unchanged repo inserts nothing.
// Unknown project: *NotFoundError. A project with no discoverable repo is a
// normal result string, not an error.
func (r *Repo) ScanChangelog(ctx context.Context, project, repoPath string) (string, error) {
	sc := &changelogScanner{repo: r, roots: ChangelogDefaultRoots()}
	if project == "" {
		return sc.scanAll(ctx)
	}
	res, found, err := sc.scanProject(ctx, project, repoPath)
	if err != nil {
		return "", err
	}
	if !found {
		return "", notFound("unknown project '%s'.", project)
	}
	if res.RepoPath == "" {
		return fmt.Sprintf("No git repo found for '%s' under %s. Pass repo_path to point at it explicitly.",
			project, strings.Join(ChangelogDefaultRoots(), ", ")), nil
	}
	return res.String(), nil
}

func (sc *changelogScanner) scanProject(ctx context.Context, name, repoPath string) (ChangelogScanResult, bool, error) {
	rows, err := sc.repo.projectsWithRepoPaths(ctx)
	if err != nil {
		return ChangelogScanResult{}, false, err
	}
	for _, row := range rows {
		if row.name == name {
			var explicit *string
			if repoPath != "" {
				explicit = &repoPath
			}
			res, err := sc.scanOne(ctx, row.id, name, row.repoPath, explicit)
			return res, true, err
		}
	}
	return ChangelogScanResult{}, false, nil
}

func (sc *changelogScanner) scanAll(ctx context.Context) (string, error) {
	rows, err := sc.repo.projectsWithRepoPaths(ctx)
	if err != nil {
		return "", err
	}
	var results []ChangelogScanResult
	for _, row := range rows {
		res, err := sc.scanOne(ctx, row.id, row.name, row.repoPath, nil)
		if err != nil {
			return "", err
		}
		results = append(results, res)
	}
	scanned := 0
	totalInserted := 0
	var changed []ChangelogScanResult
	for _, res := range results {
		if res.RepoPath == "" {
			continue
		}
		scanned++
		totalInserted += res.Inserted
		if res.Inserted > 0 {
			changed = append(changed, res)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].Inserted > changed[j].Inserted })
	var sb strings.Builder
	fmt.Fprintf(&sb, "Scanned %d repo(s); %d project(s) have none. %d new entr(ies).\n",
		scanned, len(results)-scanned, totalInserted)
	for i, res := range changed {
		if i >= 30 {
			break
		}
		fmt.Fprintf(&sb, "- %s: +%d\n", res.Project, res.Inserted)
	}
	return sb.String(), nil
}

func (sc *changelogScanner) scanOne(ctx context.Context, projectID int64, name string, recorded, explicit *string) (ChangelogScanResult, error) {
	path := sc.resolveRepo(name, recorded, explicit)
	// Remember the resolution so the next scan needs neither the walk nor the
	// caller's help — including a caller-supplied path for a repo outside the
	// roots, which is the only way such a project can ever be found again.
	if path != "" && (recorded == nil || *recorded != path) {
		if err := sc.repo.setRepoPath(ctx, projectID, &path); err != nil {
			return ChangelogScanResult{}, err
		}
	}
	if path == "" {
		return ChangelogScanResult{Project: name}, nil
	}
	entries := readGitLog(ctx, name, path)
	inserted, err := sc.repo.insertChangelog(ctx, projectID, entries)
	if err != nil {
		return ChangelogScanResult{}, err
	}
	return ChangelogScanResult{Project: name, RepoPath: path, Commits: len(entries), Inserted: inserted}, nil
}

// resolveRepo finds the project's repo. An explicitly-passed path wins, then
// the recorded one, then name matching against the discovered repos. A path
// that no longer holds a repo is discarded rather than trusted.
func (sc *changelogScanner) resolveRepo(name string, recorded, explicit *string) string {
	for _, candidate := range []*string{explicit, recorded} {
		if candidate == nil || *candidate == "" {
			continue
		}
		if isGitRepo(*candidate) {
			return *candidate
		}
	}
	sc.discover()
	return sc.discovered[changelogNormalize(name)]
}

func isGitRepo(path string) bool {
	st, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && st.IsDir()
}

// discover builds the normalized-name → repo-path index once per scan.
func (sc *changelogScanner) discover() {
	if sc.walked {
		return
	}
	sc.walked = true
	sc.discovered = map[string]string{}
	for _, root := range sc.roots {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue
		}
		walkRepos(root, root, 0, func(path string) {
			// A repo is claimed by its own directory name and, when it sits in
			// a domain subdirectory, by "<domain>-<name>" — the KB calls
			// climate/new-reality "climate-new-reality", so both must resolve.
			// Repos directly under a root get no alias: llm/shell is "shell",
			// and letting it also answer to "llm-shell" would hand one repo's
			// history to an unrelated project.
			base := filepath.Base(path)
			domain := filepath.Dir(path)
			if _, taken := sc.discovered[changelogNormalize(base)]; !taken {
				sc.discovered[changelogNormalize(base)] = path
			}
			if domain != root {
				alias := changelogNormalize(filepath.Base(domain) + "-" + base)
				if _, taken := sc.discovered[alias]; !taken {
					sc.discovered[alias] = path
				}
			}
		})
	}
}

// walkRepos calls fn for every directory containing a .git, up to
// changelogMaxDepth below root. Unreadable directories are skipped — one
// permission error must not fail a scan.
func walkRepos(root, dir string, depth int, fn func(string)) {
	if depth > changelogMaxDepth {
		return
	}
	if isGitRepo(dir) {
		fn(dir)
		return // a repo's subdirectories are its own business
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || changelogSkipDirs[name] || !e.IsDir() {
			continue
		}
		walkRepos(root, filepath.Join(dir, name), depth+1, fn)
	}
}

// readGitLog reads the repo's history and keeps the conventional commits we
// care about. Merges are excluded to avoid repeating the conventional commits
// they contain. Field separator is \x1f and record separator \x1e so commit
// subjects (which may contain anything printable) can never split a row.
// A failed git call or a malformed record loses at most one commit, never the
// scan.
func readGitLog(ctx context.Context, project, path string) []ChangelogEntry {
	out, err := exec.CommandContext(ctx, "git", "-C", path, "log", "--no-merges",
		"--pretty=format:%H%x1f%cI%x1f%an%x1f%s%x1e").Output()
	if err != nil {
		return nil
	}
	var entries []ChangelogEntry
	for _, record := range strings.Split(string(out), "\x1e") {
		record = strings.TrimSpace(record)
		if record == "" {
			continue
		}
		fields := strings.Split(record, "\x1f")
		if len(fields) != 4 {
			continue
		}
		m := changelogSubjectRE.FindStringSubmatch(fields[3])
		if m == nil {
			continue
		}
		committedAt, err := time.Parse(time.RFC3339, fields[1])
		if err != nil {
			continue
		}
		var scope, author *string
		if m[2] != "" {
			s := m[2]
			scope = &s
		}
		if fields[2] != "" {
			a := fields[2]
			author = &a
		}
		entries = append(entries, ChangelogEntry{
			Project: project, CommitHash: fields[0], CommittedAt: committedAt,
			Kind: m[1], Breaking: m[3] != "", Scope: scope, Subject: m[4], Author: author,
		})
	}
	return entries
}

var changelogNormalizeRE = regexp.MustCompile(`[^a-z0-9]+`)

// changelogNormalize folds a name to its comparable form: lowercase, every
// run of non-alphanumeric characters collapsed to a single dash. Makes
// "demimonde.go", "demimonde_go" and "demimonde-go" the same key.
func changelogNormalize(name string) string {
	return strings.Trim(changelogNormalizeRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
}
