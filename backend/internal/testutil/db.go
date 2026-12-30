// Package testutil contains test-only helpers shared across the backend.
//
// NewTestDB returns a *sql.DB on its own SQLite file (ADR-0060 R6): the baseline
// is migrated once per test binary, kept in memory as the file's bytes, and each
// test gets a copy in its own t.TempDir(). No container, no Docker, no shared
// state to truncate between tests, so tests may call t.Parallel. The handle is
// opened by dbconn.Open, the constructor `serve` uses, so every test runs with
// the production pragmas (foreign keys ON, WAL, one connection, BEGIN IMMEDIATE)
// and the pool guard in dbtx is live.
package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/migrations"
)

type TestDB struct {
	Pool *sql.DB
	// Path is the database file, for a test that needs a second handle (one it can
	// close without touching Pool), or that reopens the file.
	Path string
}

var (
	templateOnce  sync.Once
	templateBytes []byte
	templateErr   error
)

// NewTestDB returns a connection pool to a freshly migrated, empty SQLite file
// that belongs to the calling test and is removed with it.
func NewTestDB(t testing.TB) *TestDB {
	t.Helper()

	templateOnce.Do(func() { templateBytes, templateErr = buildTemplate() })
	if templateErr != nil {
		t.Fatalf("build migrated template database: %v", templateErr)
	}

	return newTestDBFrom(t, templateBytes)
}

func newTestDBFrom(t testing.TB, file []byte) *TestDB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "balances.db")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatalf("write test database: %v", err)
	}
	pool, err := dbconn.Open(path)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return &TestDB{Pool: pool, Path: path}
}

// Template is a database that is slow to fill, filled once per test binary. Each
// Copy is a separate file with the same rows. Declare one as a package variable.
type Template struct {
	once sync.Once
	file []byte
}

// Copy returns a database of the calling test's own, holding what fill wrote. The
// first call runs fill, in the calling test.
func (tpl *Template) Copy(t testing.TB, fill func(tdb *TestDB)) *TestDB {
	t.Helper()
	tpl.once.Do(func() {
		tdb := NewTestDB(t)
		fill(tdb)
		// Checkpointed, so the file alone is the whole database.
		var busy, logFrames, moved int
		if err := tdb.Pool.QueryRowContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &moved); err != nil || busy != 0 {
			t.Fatalf("checkpoint template: busy=%d err=%v", busy, err)
		}
		file, err := os.ReadFile(tdb.Path)
		if err != nil {
			t.Fatalf("read template: %v", err)
		}
		tpl.file = file
	})
	// fill's t.Fatal ends only the test that ran it; the once is spent either way.
	if tpl.file == nil {
		t.Fatal("the template database was not filled: see the first test that failed")
	}
	return newTestDBFrom(t, tpl.file)
}

// Migrated is a migrated database file at path, for a test that wants its own
// location (a nested directory, a name) rather than NewTestDB's.
func Migrated(t testing.TB, path string) *sql.DB {
	t.Helper()
	pool, err := dbconn.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := migrations.Up(context.Background(), pool); err != nil {
		t.Fatalf("migrate %s: %v", path, err)
	}
	return pool
}

// buildTemplate migrates a scratch file and returns its bytes. The scratch
// directory is removed before returning. The file is checkpointed and closed
// first, so its bytes are the whole database (no -wal file holds part of it).
func buildTemplate() ([]byte, error) {
	dir, err := os.MkdirTemp("", "balances-template-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "template.db")

	pool, err := dbconn.Open(path)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	if err := migrations.Up(ctx, pool); err != nil {
		_ = pool.Close()
		return nil, err
	}
	if _, err := pool.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("checkpoint template: %w", err)
	}
	if err := pool.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}
