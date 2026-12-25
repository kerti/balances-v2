// Package dbconn opens Balances' one SQLite file (ADR-0060 R4).
//
// The store is a single file the app owns, opened through the pure-Go
// modernc.org/sqlite driver behind database/sql. Open is the one constructor
// everything uses: `serve`, `migrate`, the CLI commands and the test harness. The
// pragmas ride in the DSN so every connection the pool ever makes carries them
// (foreign_keys is off by default and per connection; without it Restore's wipe
// and Erasure would leave local_credentials and password_reset_tokens behind).
//
// One connection, one writer, no read pool: SetMaxOpenConns(1) and every
// transaction BEGIN IMMEDIATE (_txlock=immediate). A function holding a
// transaction owns the only connection, so a call inside it that goes to the pool
// waits on a connection its own caller holds and nothing fails; dbtx.Guard makes
// that mistake fail fast instead of hanging.
package dbconn

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// DefaultBusyTimeout is how long a statement waits for the write lock before
// SQLITE_BUSY. It is also how long a second process (reset-password,
// session-token, seed-e2e) waits behind a busy server before it is refused at its
// own BEGIN, the intended failure for that case.
const DefaultBusyTimeout = 5 * time.Second

// Options are what Open lets a caller vary. The zero value is the production
// configuration; only tests shorten BusyTimeout.
type Options struct {
	BusyTimeout time.Duration
}

// Open opens the database file at path with the production pragmas and the single
// connection. It does not create the parent directory; use CheckWritable first
// where a missing or unwritable directory should be a boot error.
func Open(path string) (*sql.DB, error) {
	return OpenWith(path, Options{})
}

// OpenWith is Open with options.
func OpenWith(path string, o Options) (*sql.DB, error) {
	if o.BusyTimeout <= 0 {
		o.BusyTimeout = DefaultBusyTimeout
	}
	db, err := sql.Open("sqlite", DSN(path, o))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	return db, nil
}

// DSN is the driver's connection string for path: the four pragmas and the
// BEGIN IMMEDIATE transaction lock.
func DSN(path string, o Options) string {
	if o.BusyTimeout <= 0 {
		o.BusyTimeout = DefaultBusyTimeout
	}
	q := url.Values{}
	// busy_timeout first, so a second process opening a brand-new file waits
	// instead of failing SQLITE_BUSY while the first one switches it to WAL.
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(o.BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_txlock", "immediate")
	u := url.URL{Scheme: "file", Opaque: escapePath(path)}
	return u.String() + "?" + q.Encode()
}

// escapePath percent-encodes the characters a file: URI cannot carry bare. A
// relative path stays relative.
func escapePath(p string) string {
	u := url.URL{Path: filepath.ToSlash(p)}
	return u.EscapedPath()
}

// CheckWritable refuses a database path whose directory is missing or that the
// process cannot write to, before anything opens the file: SQLite would otherwise
// fail later with an opaque "unable to open database file" (or, for a read-only
// directory, only when the first -wal file is created).
func CheckWritable(path string) error {
	dir := filepath.Dir(path)
	st, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("database directory %q: %w", dir, err)
	}
	if !st.IsDir() {
		return fmt.Errorf("database directory %q is not a directory", dir)
	}
	f, err := os.CreateTemp(dir, ".balances-writable-*")
	if err != nil {
		return fmt.Errorf("database directory %q is not writable: %w", dir, err)
	}
	name := f.Name()
	return errors.Join(f.Close(), os.Remove(name))
}

// FileIdentity is the file a process opened, as /healthz needs it: SQLite keeps
// writing to the inode it opened even after the path is deleted or replaced, so
// the identity is what tells a healthy server from one writing to a ghost.
type FileIdentity struct {
	path string
	info os.FileInfo
}

// Identify records the file now at path. Call it after Open has made the file
// exist (opening alone is lazy; run a statement first).
func Identify(path string) (*FileIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat database file: %w", err)
	}
	return &FileIdentity{path: path, info: info}, nil
}

// Same reports whether the path still names the file this process opened.
func (f *FileIdentity) Same() bool {
	if f == nil {
		return false
	}
	now, err := os.Stat(f.path)
	if err != nil {
		return false
	}
	return os.SameFile(f.info, now)
}
