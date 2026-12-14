// Package db embeds the micrate-format SQL files copied from the Crystal
// implementation. Their order is defined by the numeric filename prefixes.
package db

import (
	"embed"
	"io/fs"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations is rooted at the embedded migrations directory, so migration
// loading sees the same flat file layout as db/migrations on disk. fs.Sub
// cannot fail for a static embed path, but keeping the panic local makes a
// future impossible misuse obvious instead of silently loading zero files.
var Migrations fs.FS = mustMigrationFS()

func mustMigrationFS() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}
