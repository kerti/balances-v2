// Package dberr is the one place the data layer reads a database error.
//
// Callers ask what kind of constraint a statement broke (Classify) and never
// match a SQLSTATE, a constraint's name or the error's text themselves
// (ADR-0060 R5). The kind comes from the driver's extended result code (2067
// unique, 1555 primary key, 275 check, 787 foreign key); SQLite makes the
// unique/primary-key split itself, so no constraint name is read. SQLite carries
// no constraint name, so no caller may depend on one: a rule that needs to tell which unique
// index fired is checked in Go before the write, and a violation nobody
// expected stays a server error (the constraint is the backstop, not the check).
package dberr

import "errors"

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

// SQLite's extended result codes for the four constraint kinds.
const (
	codeCheck      = 275  // SQLITE_CONSTRAINT_CHECK
	codeForeignKey = 787  // SQLITE_CONSTRAINT_FOREIGNKEY
	codePrimaryKey = 1555 // SQLITE_CONSTRAINT_PRIMARYKEY
	codeUnique     = 2067 // SQLITE_CONSTRAINT_UNIQUE
)

// coder is what the modernc.org/sqlite driver's *sqlite.Error offers: the
// extended result code, without this package importing the driver.
type coder interface{ Code() int }

// Classify reports which constraint kind err violated, looking through any
// wrapping. A nil or unrecognised error is KindOther.
func Classify(err error) Kind {
	var c coder
	if !errors.As(err, &c) {
		return KindOther
	}
	switch c.Code() {
	case codeUnique:
		return KindUnique
	case codePrimaryKey:
		return KindPrimaryKey
	case codeCheck:
		return KindCheck
	case codeForeignKey:
		return KindForeignKey
	default:
		return KindOther
	}
}

// IsUnique reports whether err is a unique violation (not a primary key one).
func IsUnique(err error) bool {
	return Classify(err) == KindUnique
}
