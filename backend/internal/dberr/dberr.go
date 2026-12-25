// Package dberr is the one place the data layer reads a database error.
//
// Callers ask what kind of constraint a statement broke (Classify) and never
// match a SQLSTATE, a constraint's name or the error's text themselves
// (ADR-0060 R5). On Postgres the kind comes from pgx's error; the SQLite swap
// replaces that one function with the driver's extended result codes (2067,
// 1555, 275, 787) and nothing above it changes. SQLite carries no constraint
// name, so no caller may depend on one: a rule that needs to tell which unique
// index fired is checked in Go before the write, and a violation nobody
// expected stays a server error (the constraint is the backstop, not the check).
package dberr

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Kind is the class of constraint a statement violated.
type Kind int

const (
	// KindOther is anything else, including nil: not a constraint violation this
	// package classifies (a NOT NULL, a numeric overflow, a connection error).
	KindOther Kind = iota
	// KindUnique is a UNIQUE constraint or unique index, including the partial
	// unique indexes that guard one live row per slot.
	KindUnique
	// KindPrimaryKey is a primary key collision, which Go-generated ids make a
	// bug or a Restore into an instance that already holds the id.
	KindPrimaryKey
	// KindCheck is a CHECK constraint.
	KindCheck
	// KindForeignKey is a foreign key, referencing or referenced.
	KindForeignKey
)

func (k Kind) String() string {
	switch k {
	case KindUnique:
		return "unique"
	case KindPrimaryKey:
		return "primary key"
	case KindCheck:
		return "check"
	case KindForeignKey:
		return "foreign key"
	default:
		return "other"
	}
}

// Classify reports which constraint kind err violated, looking through any
// wrapping. A nil or unrecognised error is KindOther.
func Classify(err error) Kind {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return KindOther
	}
	switch pgErr.Code {
	case "23505":
		// Postgres raises one SQLSTATE for a unique index and a primary key; its
		// own naming (`<table>_pkey`) is the only thing that tells them apart,
		// and it is read here, inside the Postgres half of the classifier, so
		// that SQLite's separate code (1555) makes the same split at the swap.
		if strings.HasSuffix(pgErr.ConstraintName, "_pkey") {
			return KindPrimaryKey
		}
		return KindUnique
	case "23514":
		return KindCheck
	case "23503":
		return KindForeignKey
	default:
		return KindOther
	}
}

// IsUnique reports whether err is a unique violation (not a primary key one).
func IsUnique(err error) bool {
	return Classify(err) == KindUnique
}
