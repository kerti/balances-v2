package dberr_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// The classifier reads the driver's error, never a constraint's name or the
// message: the same four kinds come out whichever table raised them.
//
// covers: INV-INTEGRITY-07
func TestClassify_synthetic(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want dberr.Kind
	}{
		{"nil", nil, dberr.KindOther},
		{"not a database error", errors.New("boom"), dberr.KindOther},
		{"unique", &pgconn.PgError{Code: "23505", ConstraintName: "whatever_idx"}, dberr.KindUnique},
		{"unique, no constraint name at all", &pgconn.PgError{Code: "23505"}, dberr.KindUnique},
		{"primary key", &pgconn.PgError{Code: "23505", ConstraintName: "assets_pkey"}, dberr.KindPrimaryKey},
		{"check", &pgconn.PgError{Code: "23514", ConstraintName: "x_chk"}, dberr.KindCheck},
		{"foreign key", &pgconn.PgError{Code: "23503"}, dberr.KindForeignKey},
		{"not null is not classified", &pgconn.PgError{Code: "23502"}, dberr.KindOther},
		{"numeric overflow is not classified", &pgconn.PgError{Code: "22003"}, dberr.KindOther},
		{"wrapped once", fmt.Errorf("create tag: %w", &pgconn.PgError{Code: "23505"}), dberr.KindUnique},
		{"wrapped twice", fmt.Errorf("a: %w", fmt.Errorf("b: %w", &pgconn.PgError{Code: "23514"})), dberr.KindCheck},
		{"no rows is not a violation", sql.ErrNoRows, dberr.KindOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := dberr.Classify(tc.err); got != tc.want {
				t.Errorf("Classify = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsUnique(t *testing.T) {
	if !dberr.IsUnique(&pgconn.PgError{Code: "23505", ConstraintName: "tags_household_name_live"}) {
		t.Error("a unique index violation is not IsUnique")
	}
	if dberr.IsUnique(&pgconn.PgError{Code: "23505", ConstraintName: "tags_pkey"}) {
		t.Error("a primary key violation is IsUnique: it must be its own kind")
	}
	if dberr.IsUnique(&pgconn.PgError{Code: "23514"}) || dberr.IsUnique(nil) {
		t.Error("a check violation or nil is IsUnique")
	}
}

// A real Postgres, through the stdlib driver and database/sql, raises errors the
// classifier reads: one temp table with a unique column, a partial unique index
// (how a Snapshot month is guarded), a CHECK and a foreign key.
//
// covers: INV-INTEGRITY-07
func TestClassify_livePostgres(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()

	// Temp tables live on one connection.
	conn, err := tdb.Pool.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	// The temp tables (and the session zone) live on this session: discard it
	// rather than return it to the shared pool, or a later test inherits them.
	defer func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}()

	for _, ddl := range []string{
		`CREATE TEMP TABLE parent (id int PRIMARY KEY, u int UNIQUE)`,
		`CREATE TEMP TABLE child (
			id int PRIMARY KEY,
			parent_id int REFERENCES parent(id),
			n int CHECK (n > 0),
			slot int, live boolean NOT NULL DEFAULT true)`,
		`CREATE UNIQUE INDEX child_slot_idx ON child (slot) WHERE live`,
		`INSERT INTO parent (id, u) VALUES (1, 10)`,
		`INSERT INTO child (id, parent_id, n, slot) VALUES (1, 1, 5, 7)`,
	} {
		if _, err := conn.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}

	cases := []struct {
		name string
		stmt string
		want dberr.Kind
	}{
		{"unique column", `INSERT INTO parent (id, u) VALUES (2, 10)`, dberr.KindUnique},
		{"partial unique index", `INSERT INTO child (id, parent_id, n, slot) VALUES (2, 1, 5, 7)`, dberr.KindUnique},
		{"primary key", `INSERT INTO parent (id, u) VALUES (1, 11)`, dberr.KindPrimaryKey},
		{"check", `INSERT INTO child (id, parent_id, n, slot) VALUES (3, 1, 0, 8)`, dberr.KindCheck},
		{"foreign key", `INSERT INTO child (id, parent_id, n, slot) VALUES (4, 99, 1, 9)`, dberr.KindForeignKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.ExecContext(ctx, tc.stmt)
			if err == nil {
				t.Fatal("the statement succeeded")
			}
			if got := dberr.Classify(err); got != tc.want {
				t.Errorf("Classify = %v, want %v (err: %v)", got, tc.want, err)
			}
		})
	}

	t.Run("a soft-deleted row releases the partial index slot", func(t *testing.T) {
		if _, err := conn.ExecContext(ctx, `UPDATE child SET live = false WHERE id = 1`); err != nil {
			t.Fatalf("soft delete: %v", err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO child (id, parent_id, n, slot) VALUES (5, 1, 5, 7)`); err != nil {
			t.Fatalf("re-insert into the freed slot: %v", err)
		}
	})
}

func TestKind_String(t *testing.T) {
	for k, want := range map[dberr.Kind]string{
		dberr.KindOther: "other", dberr.KindUnique: "unique", dberr.KindPrimaryKey: "primary key",
		dberr.KindCheck: "check", dberr.KindForeignKey: "foreign key",
	} {
		if got := k.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(k), got, want)
		}
	}
}
