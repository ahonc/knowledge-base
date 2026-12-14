// Package migrate is a Go port of the micrate migration runner used by the
// Crystal kb-mcp. It reads the same `-- +micrate` annotated .sql files and
// records versions in the same micrate_db_version table, so a database
// migrated by either implementation is interchangeable.
package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const cmdPrefix = "-- +micrate "

// migrationFile matches the micrate naming convention: a numeric version
// (timestamp), an underscore, a descriptive name, and the .sql extension.
var migrationFile = regexp.MustCompile(`^(\d+)_.+\.sql$`)

// Migration is one micrate .sql file. Version is the numeric filename prefix.
type Migration struct {
	Version int64
	Name    string
	Source  string
}

// Statements splits the migration source into executable SQL statements for
// one direction. It is a direct port of micrate's algorithm (itself ported
// from Goose): sections are delimited by `-- +micrate Up/Down`; inside an
// active section a statement ends at a line whose code part (before `--`)
// ends with a semicolon, except inside StatementBegin/StatementEnd blocks,
// where semicolons are part of the body (e.g. plpgsql functions) and the
// whole block is one statement.
//
// Like micrate, the directive lines themselves are written into the output;
// they are valid SQL comments and harmless to execute.
func (m Migration) Statements(up bool) []string {
	var statements []string

	var buf strings.Builder
	statementEnded := false
	ignoreSemicolons := false
	directionActive := false

	for _, line := range strings.Split(m.Source, "\n") {
		if strings.HasPrefix(line, cmdPrefix) {
			switch strings.TrimSpace(line[len(cmdPrefix):]) {
			case "Up":
				directionActive = up
			case "Down":
				directionActive = !up
			case "StatementBegin":
				if directionActive {
					ignoreSemicolons = true
				}
			case "StatementEnd":
				if directionActive {
					statementEnded = ignoreSemicolons
					ignoreSemicolons = false
				}
			}
		}

		if !directionActive {
			continue
		}

		buf.WriteString(line + "\n")

		if (!ignoreSemicolons && endsWithSemicolon(line)) || statementEnded {
			statementEnded = false
			statements = append(statements, buf.String())
			buf.Reset()
		}
	}

	return statements
}

func endsWithSemicolon(line string) bool {
	code, _, _ := strings.Cut(line, "--")
	return strings.HasSuffix(strings.TrimSpace(code), ";")
}

// Load reads every micrate migration file from fsys (flat, as in
// db/migrations), ordered by version.
func Load(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}
	var migrations []Migration
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationFile.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse version of %s: %w", entry.Name(), err)
		}
		source, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, Migration{Version: version, Name: entry.Name(), Source: string(source)})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Version < migrations[j].Version })
	return migrations, nil
}

// StatusRow is the applied state of one migration file.
type StatusRow struct {
	Migration Migration
	Applied   bool
	AppliedAt time.Time
}

// versionRecord is one row of micrate_db_version. The most recent record per
// version decides whether that migration is currently applied.
type versionRecord struct {
	version   int64
	applied   bool
	timestamp time.Time
}

func ensureVersionTable(ctx context.Context, pool *pgxpool.Pool) error {
	// Same schema micrate's postgres dialect creates. IF NOT EXISTS is
	// equivalent to micrate's probe-then-create, minus the race.
	_, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS micrate_db_version (
		id serial NOT NULL,
		version_id bigint NOT NULL,
		is_applied boolean NOT NULL,
		tstamp timestamp NULL default now(),
		PRIMARY KEY(id)
	)`)
	return err
}

func readVersionRecords(ctx context.Context, pool *pgxpool.Pool) ([]versionRecord, error) {
	rows, err := pool.Query(ctx, "SELECT version_id, is_applied, tstamp FROM micrate_db_version ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []versionRecord
	for rows.Next() {
		var r versionRecord
		if err := rows.Scan(&r.version, &r.applied, &r.timestamp); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}

// appliedVersions reduces the version history: rows come last-first, so the
// first record seen for each version is the current state (micrate's
// extract_dbversion, generalized to every version rather than stopping at
// the first applied one).
func appliedVersions(records []versionRecord) map[int64]versionRecord {
	latest := make(map[int64]versionRecord)
	for _, r := range records {
		if _, seen := latest[r.version]; !seen {
			latest[r.version] = r
		}
	}
	return latest
}

// dbVersion is the current schema version: the newest record that is applied,
// walking last-first and skipping versions whose latest record is a rollback.
func dbVersion(records []versionRecord) int64 {
	skipped := make(map[int64]bool)
	for _, r := range records {
		if skipped[r.version] {
			continue
		}
		if r.applied {
			return r.version
		}
		skipped[r.version] = true
	}
	return 0
}

// Apply runs every pending Up migration in ascending version order, each in
// its own transaction (Postgres has transactional DDL), recording one
// is_applied row per migration in micrate_db_version inside the same
// transaction. It returns the migrations applied, in order. Like micrate,
// applying is refused when an unapplied migration sorts before the current
// version — applying it would silently skip history.
func Apply(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]Migration, error) {
	migrations, err := Load(fsys)
	if err != nil {
		return nil, err
	}
	if err := ensureVersionTable(ctx, pool); err != nil {
		return nil, fmt.Errorf("create micrate_db_version: %w", err)
	}
	records, err := readVersionRecords(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("read micrate_db_version: %w", err)
	}
	current := dbVersion(records)
	applied := appliedVersions(records)

	var pending []Migration
	for _, m := range migrations {
		if applied[m.Version].applied {
			continue
		}
		if m.Version < current {
			return nil, fmt.Errorf("unordered migration %s (version %d below current %d): refusing to apply out of order", m.Name, m.Version, current)
		}
		pending = append(pending, m)
	}

	var done []Migration
	for _, m := range pending {
		statements := m.Statements(true)
		if len(statements) == 0 {
			return done, fmt.Errorf("migration %s has no Up statements", m.Name)
		}
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return done, fmt.Errorf("begin migration %s: %w", m.Name, err)
		}
		for _, stmt := range statements {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				_ = tx.Rollback(ctx)
				return done, fmt.Errorf("migration %s failed: %w", m.Name, err)
			}
		}
		if _, err := tx.Exec(ctx, "INSERT INTO micrate_db_version (version_id, is_applied) VALUES ($1, $2)", m.Version, true); err != nil {
			_ = tx.Rollback(ctx)
			return done, fmt.Errorf("record migration %s: %w", m.Name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return done, fmt.Errorf("commit migration %s: %w", m.Name, err)
		}
		done = append(done, m)
	}
	return done, nil
}

// Status reports the applied state of every migration file in fsys, ordered
// by version. It creates micrate_db_version if missing, mirroring micrate's
// status behaviour.
func Status(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]StatusRow, error) {
	migrations, err := Load(fsys)
	if err != nil {
		return nil, err
	}
	if err := ensureVersionTable(ctx, pool); err != nil {
		return nil, fmt.Errorf("create micrate_db_version: %w", err)
	}
	records, err := readVersionRecords(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("read micrate_db_version: %w", err)
	}
	applied := appliedVersions(records)

	rows := make([]StatusRow, 0, len(migrations))
	for _, m := range migrations {
		row := StatusRow{Migration: m}
		if rec, ok := applied[m.Version]; ok && rec.applied {
			row.Applied = true
			row.AppliedAt = rec.timestamp
		}
		rows = append(rows, row)
	}
	return rows, nil
}
