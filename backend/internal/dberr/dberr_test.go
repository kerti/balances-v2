package dberr_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// coded stands in for the driver's *sqlite.Error: all Classify needs of it is the
// extended result code.
type coded struct{ code int }

func (e *coded) Error() string { return fmt.Sprintf("constraint failed (%d)", e.code) }
func (e *coded) Code() int     { return e.code }

// The classifier reads the driver's extended result code, never a constraint's
// name or the message: the same four kinds come out whichever table raised them.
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
		{"unique", &coded{2067}, dberr.KindUnique},
		{"primary key", &coded{1555}, dberr.KindPrimaryKey},
		{"check", &coded{275}, dberr.KindCheck},
		{"foreign key", &coded{787}, dberr.KindForeignKey},
		{"not null is not classified", &coded{1299}, dberr.KindOther},
		{"a plain constraint code is not classified", &coded{19}, dberr.KindOther},
		{"busy is not classified", &coded{5}, dberr.KindOther},
		{"wrapped once", fmt.Errorf("create tag: %w", &coded{2067}), dberr.KindUnique},
		{"wrapped twice", fmt.Errorf("a: %w", fmt.Errorf("b: %w", &coded{275})), dberr.KindCheck},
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
	if !dberr.IsUnique(&coded{2067}) {
		t.Error("a unique violation is not IsUnique")
	}
	if dberr.IsUnique(&coded{1555}) {
		t.Error("a primary key violation is IsUnique: it must be its own kind")
	}
	if dberr.IsUnique(&coded{275}) || dberr.IsUnique(nil) {
		t.Error("a check violation or nil is IsUnique")
	}
}

// A real SQLite, through the modernc driver and database/sql, raises errors the
// classifier reads: a unique column, a partial unique index (how a Snapshot month
// is guarded), a primary key, a CHECK and a foreign key. A rowid-alias primary
// key and a TEXT one raise different codes in SQLite; both must read as the
// primary key.
//
// covers: INV-INTEGRITY-07
func TestClassify_liveSQLite(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()

	for _, ddl := range []string{
		`CREATE TABLE tparent (id TEXT PRIMARY KEY, u INTEGER UNIQUE) STRICT`,
		`CREATE TABLE tchild (
			id INTEGER PRIMARY KEY,
			parent_id TEXT REFERENCES tparent(id),
			n INTEGER CHECK (n > 0),
			slot INTEGER, live INTEGER NOT NULL DEFAULT 1) STRICT`,
		`CREATE UNIQUE INDEX tchild_slot_idx ON tchild (slot) WHERE live = 1`,
		`INSERT INTO tparent (id, u) VALUES ('a', 10)`,
		`INSERT INTO tchild (id, parent_id, n, slot) VALUES (1, 'a', 5, 7)`,
	} {
		if _, err := tdb.Pool.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}

	cases := []struct {
		name string
		stmt string
		want dberr.Kind
	}{
		{"unique column", `INSERT INTO tparent (id, u) VALUES ('b', 10)`, dberr.KindUnique},
		{"partial unique index", `INSERT INTO tchild (id, parent_id, n, slot) VALUES (2, 'a', 5, 7)`, dberr.KindUnique},
		{"primary key, text", `INSERT INTO tparent (id, u) VALUES ('a', 11)`, dberr.KindPrimaryKey},
		{"primary key, integer", `INSERT INTO tchild (id, parent_id, n, slot) VALUES (1, 'a', 5, 8)`, dberr.KindPrimaryKey},
		{"check", `INSERT INTO tchild (id, parent_id, n, slot) VALUES (3, 'a', 0, 8)`, dberr.KindCheck},
		{"foreign key", `INSERT INTO tchild (id, parent_id, n, slot) VALUES (4, 'zzz', 1, 9)`, dberr.KindForeignKey},
		{"not null is not classified", `INSERT INTO tchild (id, parent_id, n, slot, live) VALUES (6, 'a', 1, 9, NULL)`, dberr.KindOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tdb.Pool.ExecContext(ctx, tc.stmt)
			if err == nil {
				t.Fatal("the statement succeeded")
			}
			if got := dberr.Classify(err); got != tc.want {
				t.Errorf("Classify = %v, want %v (err: %v)", got, tc.want, err)
			}
		})
	}

	t.Run("a soft-deleted row releases the partial index slot", func(t *testing.T) {
		if _, err := tdb.Pool.ExecContext(ctx, `UPDATE tchild SET live = 0 WHERE id = 1`); err != nil {
			t.Fatalf("soft delete: %v", err)
		}
		if _, err := tdb.Pool.ExecContext(ctx, `INSERT INTO tchild (id, parent_id, n, slot) VALUES (5, 'a', 5, 7)`); err != nil {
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
