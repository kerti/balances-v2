// Package dbjson holds the repo-owned type for a JSON document column
// (ADR-0060 R3).
//
// A jsonb column is TEXT on SQLite, guarded by CHECK (json_valid(x)). The driver
// binds a Go []byte as a BLOB, and a STRICT TEXT column refuses a BLOB, so the
// sqlc override for those columns is Text: a []byte that writes itself as the
// string it holds. Reading is the reverse; assignment from and to a plain []byte
// compiles as it always did.
package dbjson

import (
	"database/sql/driver"
	"fmt"
)

// Text is a JSON document held as bytes and stored as TEXT.
type Text []byte

// Value implements driver.Valuer: the document as a string, so it is stored as
// TEXT. A nil Text is NULL, never a BLOB.
func (t Text) Value() (driver.Value, error) {
	if t == nil {
		return nil, nil
	}
	return string(t), nil
}

// Scan implements sql.Scanner for TEXT (and a BLOB, for a value written by a
// tool that did not know better).
func (t *Text) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*t = nil
	case string:
		*t = Text(v)
	case []byte:
		*t = append(Text(nil), v...)
	default:
		return fmt.Errorf("dbjson: cannot scan %T into a Text", src)
	}
	return nil
}
