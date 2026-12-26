package dbtx

import (
	"context"
	"database/sql"
)

// GuardForTest is the guarded handle behind NewQueries, for a test that calls its
// four methods directly.
func GuardForTest(pool *sql.DB) interface {
	ExecContext(ctx context.Context, q string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...interface{}) *sql.Row
	PrepareContext(ctx context.Context, q string) (*sql.Stmt, error)
} {
	return guard{pool}
}
