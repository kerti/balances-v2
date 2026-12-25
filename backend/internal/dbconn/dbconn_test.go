package dbconn_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/dbconn"
)

// The constructor `serve`, the CLI commands and the tests all use puts the four
// pragmas on the connection, and they are read back from the live connection,
// not trusted from the DSN text: a DSN the driver silently ignored would pass a
// string comparison and leave foreign keys off, which is the failure that
// matters (Restore's wipe and Erasure rely on them being ON, ADR-0060 R4).
//
// covers: INV-INTEGRITY-08
func TestOpen_AppliesTheProductionPragmas(t *testing.T) {
	pool, err := dbconn.Open(filepath.Join(t.TempDir(), "balances.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = pool.Close() }()
	ctx := context.Background()

	want := map[string]string{
		"journal_mode": "wal",
		"busy_timeout": "5000",
		"foreign_keys": "1",
		"synchronous":  "2", // FULL
	}
	for _, name := range []string{"journal_mode", "busy_timeout", "foreign_keys", "synchronous"} {
		var got string
		if err := pool.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", name, err)
		}
		if got != want[name] {
			t.Errorf("PRAGMA %s = %q, want %q", name, got, want[name])
		}
	}
	// check constraints are enforced: a build that turned them off would let every
	// range and form CHECK in the baseline pass.
	var ignore string
	if err := pool.QueryRowContext(ctx, "PRAGMA ignore_check_constraints").Scan(&ignore); err != nil || ignore != "0" {
		t.Errorf("ignore_check_constraints = %q (%v), want 0", ignore, err)
	}
}

// One connection: the pool never opens a second, and the settings above are on
// the only one there is.
//
// covers: INV-INTEGRITY-08
func TestOpen_OneConnection(t *testing.T) {
	pool, err := dbconn.Open(filepath.Join(t.TempDir(), "balances.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = pool.Close() }()
	if got := pool.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("MaxOpenConnections = %d, want 1", got)
	}
}

// Every write transaction is BEGIN IMMEDIATE (the DSN's _txlock): a second
// connection cannot begin while the first holds one, even before either writes.
//
// covers: INV-INTEGRITY-11
func TestOpen_TransactionsBeginImmediate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "balances.db")
	a, err := dbconn.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := dbconn.OpenWith(path, dbconn.Options{BusyTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	ctx := context.Background()
	tx, err := a.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("first begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	// No statement has run in tx: only an IMMEDIATE begin already holds the lock.
	if _, err := b.BeginTx(ctx, nil); err == nil {
		t.Error("a second writer began while the first held a transaction that had written nothing: the begin is deferred, not immediate")
	}
}

// The directory must exist and be writable, or boot refuses with a message that
// names it, before SQLite fails later with "unable to open database file".
func TestCheckWritable(t *testing.T) {
	dir := t.TempDir()
	if err := dbconn.CheckWritable(filepath.Join(dir, "balances.db")); err != nil {
		t.Errorf("a writable directory refused: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".balances-writable-*")); len(leftovers) != 0 {
		t.Errorf("the writability probe left %v behind", leftovers)
	}

	err := dbconn.CheckWritable(filepath.Join(dir, "missing", "balances.db"))
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("a missing directory: err = %v, want a refusal naming it", err)
	}

	if os.Getuid() != 0 { // root writes anywhere
		ro := filepath.Join(dir, "readonly")
		if err := os.Mkdir(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		err := dbconn.CheckWritable(filepath.Join(ro, "balances.db"))
		if err == nil || !strings.Contains(err.Error(), "not writable") {
			t.Errorf("a read-only directory: err = %v, want a not-writable refusal", err)
		}
	}
}

// The path survives the DSN: a space, a hash and a question mark in a directory
// name must not be read as URI syntax.
func TestOpen_PathsWithAwkwardCharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a b#c?d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "balances.db")
	pool, err := dbconn.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	if _, err := pool.ExecContext(context.Background(), "CREATE TABLE t (x INTEGER) STRICT"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the database is not at the path asked for: %v", err)
	}
}

// The bundled SQLite is the one the schema was written against: STRICT tables
// need 3.37, RETURNING 3.35, and the column-level forms the baseline uses are
// checked here against the library actually linked, not one on the developer's
// machine.
//
// covers: INV-INTEGRITY-08
func TestBundledSQLiteIsNewEnough(t *testing.T) {
	pool, err := dbconn.Open(filepath.Join(t.TempDir(), "balances.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	var v string
	if err := pool.QueryRowContext(context.Background(), "SELECT sqlite_version()").Scan(&v); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(v, ".")
	major, _ := strconv.Atoi(parts[0])
	minor, _ := strconv.Atoi(parts[1])
	if major < 3 || (major == 3 && minor < 37) {
		t.Errorf("bundled SQLite is %s, the schema needs 3.37 or newer (STRICT tables)", v)
	}
}

// modernc.org/sqlite is generated against exactly one modernc.org/libc, and the
// two must move together: a libc newer or older than the one sqlite's own go.mod
// names is an untested pair (ADR-0060 R4). The module cache is read through `go
// list`, so this compares what is built, not what is written.
//
// covers: INV-INTEGRITY-08
func TestModerncPairHasNotDrifted(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain on PATH")
	}
	run := func(args ...string) string {
		out, err := exec.Command("go", args...).Output()
		if err != nil {
			t.Fatalf("go %s: %v", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out))
	}
	// The libc the build resolves to, after any replace directive.
	resolved := run("list", "-m", "-f", "{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}", "modernc.org/libc")
	// The libc sqlite's own go.mod requires.
	sqliteDir := run("list", "-m", "-f", "{{.Dir}}", "modernc.org/sqlite")
	gomod, err := os.ReadFile(filepath.Join(sqliteDir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for _, line := range strings.Split(string(gomod), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "modernc.org/libc" {
			want = f[1]
		}
	}
	if want == "" {
		t.Fatal("modernc.org/sqlite's go.mod names no modernc.org/libc")
	}
	if resolved != want {
		t.Errorf("modernc.org/libc resolves to %s, modernc.org/sqlite is built against %s: bump them together (the Dependabot group) or pin libc", resolved, want)
	}
}
