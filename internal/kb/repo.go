package kb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repo is the PostgreSQL data-access layer. Postgres is canonical; markdown
// files are an export rendered from these rows, never a second source of truth.
type Repo struct {
	Pool *pgxpool.Pool
}

const (
	// expectedSchemaVersion is the newest migration whose tables this server
	// uses. It mirrors the Crystal guard exactly; the migration ledger itself
	// remains the authority, so this is a startup check rather than a fork of
	// schema versioning.
	expectedSchemaVersion int64 = 20261020120000
	connectAttempts             = 10
	connectRetryDelay           = 500 * time.Millisecond
)

func Open(ctx context.Context, databaseURL string) (*Repo, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 8
	cfg.MinConns = 1
	cfg.MaxConnLifetime = time.Hour

	// launchd can start kb-mcp while Postgres is still booting. Crystal used
	// ten half-second probes; keep that operational contract instead of making
	// the service flap and wait for launchd's backoff.
	var pool *pgxpool.Pool
	var lastErr error
	for attempt := 1; attempt <= connectAttempts; attempt++ {
		pool, err = pgxpool.NewWithConfig(ctx, cfg)
		if err == nil {
			err = pool.Ping(ctx)
		}
		if err == nil {
			break
		}
		lastErr = err
		if pool != nil {
			pool.Close()
			pool = nil
		}
		slog.Warn("postgres not ready", "attempt", attempt, "max_attempts", connectAttempts, "error", err)
		if attempt != connectAttempts {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(connectRetryDelay):
			}
		}
	}
	if pool == nil {
		return nil, fmt.Errorf("kb-mcp: could not connect to Postgres at %s after %d attempts: %w", redactDatabaseURL(databaseURL), connectAttempts, lastErr)
	}
	repo := &Repo{Pool: pool}
	if err := repo.schemaReady(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return repo, nil
}

var databasePasswordRE = regexp.MustCompile(`://([^:@/]+):[^@/]+@`)

func redactDatabaseURL(url string) string {
	return databasePasswordRE.ReplaceAllString(url, `://$1:***@`)
}

func (r *Repo) Close() { r.Pool.Close() }

// DuplicateChunkError is a domain error: an edit would make two chunks the
// same record. The caller should update or place the existing chunk instead.
type DuplicateChunkError struct{ Message string }

func (e *DuplicateChunkError) Error() string { return e.Message }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func (r *Repo) schemaReady(ctx context.Context) error {
	applied := int64(0)
	if err := r.Pool.QueryRow(ctx,
		`SELECT coalesce(max(version_id), 0)::bigint FROM micrate_db_version WHERE is_applied`,
	).Scan(&applied); err != nil {
		// A missing ledger is exactly what an unmigrated database looks like;
		// report version zero rather than exposing the implementation detail.
		applied = 0
	}

	tablesPresent := false
	if err := r.Pool.QueryRow(ctx,
		`SELECT to_regclass('public.projects') IS NOT NULL
		 AND to_regclass('public.documents') IS NOT NULL
		 AND to_regclass('public.chunks') IS NOT NULL
		 AND to_regclass('public.chunk_enhancements') IS NOT NULL`,
	).Scan(&tablesPresent); err != nil {
		tablesPresent = false
	}
	if tablesPresent && applied >= expectedSchemaVersion {
		return nil
	}
	appliedText := fmt.Sprintf("%d", applied)
	if applied == 0 {
		appliedText = "none"
	}
	return fmt.Errorf("kb-mcp: database schema is not up to date.\n  applied version: %s\n  expected: >= %d\n  core tables present: %t\nRun migrations first: DATABASE_URL=... kb-mcp migrate", appliedText, expectedSchemaVersion, tablesPresent)
}

func (r *Repo) Ready(ctx context.Context) error { return r.schemaReady(ctx) }
