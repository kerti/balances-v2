package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// seed-e2e empties every application table, so it only ever touches the
// end-to-end file: any other path, the dev database above all, is refused before
// anything is opened (ADR-0024; the Postgres-era guard was the database's name).
//
// covers: INV-INTEGRITY-12
func TestCheckE2EPath(t *testing.T) {
	for _, ok := range []string{"balances_e2e.db", "/tmp/x/balances_e2e.db", "./data/balances_e2e.db"} {
		if err := checkE2EPath(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"balances.db", "./balances.db", "/data/balances.db", "balances_e2e.db.bak", "xbalances_e2e.db", "balances_e2e", ""} {
		err := checkE2EPath(bad)
		if err == nil {
			t.Errorf("%q accepted: seed-e2e would empty it", bad)
			continue
		}
		if !strings.Contains(err.Error(), e2eDatabaseFile) {
			t.Errorf("%q: refusal %q does not name the file it expects", bad, err)
		}
	}
}

// A refused seed leaves the file it was pointed at untouched, even when it holds
// data.
//
// covers: INV-INTEGRITY-12
func TestSeedE2ERefusesTheDevDatabaseAndLeavesItAlone(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	user := testutil.CreateHouseholdWithUser(t, dbtx.NewQueries(tdb.Pool), "Alice")
	_ = tdb.Pool.Close()

	t.Setenv("BALANCES_DATABASE_PATH", tdb.Path)
	err := seedE2ECmd()
	if err == nil || !strings.Contains(err.Error(), "refusing to seed") {
		t.Fatalf("seedE2ECmd on %s: err = %v, want a refusal", filepath.Base(tdb.Path), err)
	}

	pool, err := openDatabase(context.Background(), tdb.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	var n int
	if err := pool.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM users WHERE id = ?1`, user.ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("the refused seed touched the file: users matching = %d (%v), want 1", n, err)
	}
}

// The end-to-end seed, on its own file: every table is emptied (the
// households<->users cycle included, which has no row-by-row delete order) and
// the fixture is written. Counts are raw.
//
// covers: INV-INTEGRITY-12
func TestSeedE2EEmptiesAndReseedsItsOwnFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), e2eDatabaseFile)
	t.Setenv("BALANCES_DATABASE_PATH", path)
	t.Setenv("BALANCES_AUTH_GOOGLE_ENABLED", "true")

	// Leave rubbish in a first run, then seed again over it.
	if err := seedE2ECmd(); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	pool, err := openDatabase(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbtx.NewQueries(pool).CreateHousehold(context.Background(), db.CreateHouseholdParams{
		DisplayName: "Leftover", ReportingCurrency: "IDR", NewID: uuid.New(), Now: testutil.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	_ = pool.Close()

	if err := seedE2ECmd(); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	pool, err = openDatabase(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	count := func(q string) int {
		var n int
		if err := pool.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	if got := count(`SELECT COUNT(*) FROM households`); got != 1 {
		t.Errorf("households = %d, want only the fixture's", got)
	}
	if got := count(`SELECT COUNT(*) FROM households WHERE display_name = 'Leftover'`); got != 0 {
		t.Errorf("the leftover household survived the reseed")
	}
	if got := count(`SELECT COUNT(*) FROM users`); got != 3 {
		t.Errorf("users = %d, want Alice, Bob and Carol", got)
	}
	if got := count(`SELECT COUNT(*) FROM sessions`); got != 1 {
		t.Errorf("sessions = %d, want Alice's one", got)
	}
	if got := count(`SELECT COUNT(*) FROM pragma_foreign_key_check`); got != 0 {
		t.Errorf("foreign_key_check reports %d violations after the seed", got)
	}
}

// Opening a database in a directory that does not exist is refused with the
// directory named, before SQLite's opaque error.
func TestOpenDatabaseRefusesAMissingDirectory(t *testing.T) {
	_, err := openDatabase(context.Background(), filepath.Join(t.TempDir(), "nope", "balances.db"))
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("err = %v, want a refusal naming the missing directory", err)
	}
	if _, statErr := os.Stat(filepath.Join(os.TempDir(), "nope")); statErr == nil {
		t.Error("a directory was created")
	}
}

// migrate, reset-password, session-token and seed-e2e refuse a pre-rename name
// the way serve does: they all start from config.Load.
//
// covers: INV-SERVING-09
func TestCLIRefusesPreRenameNames(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	for name, run := range map[string]func() error{
		"migrate":        func() error { return migrateCmd([]string{"status"}) },
		"seed-e2e":       seedE2ECmd,
		"reset-password": func() error { return resetPasswordCmd([]string{"a@example.com"}) },
		"session-token":  func() error { return sessionTokenCmd([]string{"a@example.com"}) },
	} {
		t.Run(name, func(t *testing.T) {
			err := run()
			if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "BALANCES_DATABASE_PATH") {
				t.Errorf("err = %v, want a refusal naming DATABASE_URL and BALANCES_DATABASE_PATH", err)
			}
		})
	}
}

// The maintenance commands refuse a path with no database instead of creating
// and migrating an empty one beside the real file (a typo, or the wrong cwd).
func TestOpenExistingDatabase_refusesAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "balance.db")
	if _, err := openExistingDatabase(path); err == nil || !strings.Contains(err.Error(), "no database at") {
		t.Fatalf("openExistingDatabase(missing) err = %v, want a refusal", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was created at %s (stat err %v)", path, err)
	}
}
