package migrations

import (
	"context"
	"database/sql"
	"embed"
	"fmt"

	"github.com/pressly/goose/v3"
)

//go:embed *.sql
var FS embed.FS

// Up applies every pending migration to db (a SQLite database; ADR-0060). It is
// the one place the dialect is named, so `migrate`, `serve` and the test harness
// cannot disagree. goose's own bookkeeping table is goose_db_version.
//
// It uses goose's Provider, not the package-level functions, so it holds no
// global state and tests may run in parallel.
func Up(ctx context.Context, db *sql.DB) error {
	p, err := goose.NewProvider(goose.DialectSQLite3, db, FS)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}
