package scaled

import (
	"database/sql/driver"
	"fmt"

	"github.com/shopspring/decimal"
)

// Num4 and Num8 are the Go types sqlc wires to the scaled INTEGER columns
// (sqlc.yaml overrides, ADR-0060 R1): a decimal.Decimal that is stored as value
// x 10^scale. The embedded Decimal is the value the rest of the program reads and
// computes with, and its JSON and text forms are promoted unchanged, so the wire
// and the Backup carry the strings they always did (INV-BACKUP-11).
//
// The conversion is Fixed4 / Fixed8 (Value quantises half away from zero, as
// NUMERIC did, and refuses what does not fit int64; the column's own range is the
// CHECK's and the Go validators'). Doing it in driver.Valuer rather than at every
// call site means a value that cannot be stored fails the statement that writes
// it, never silently clamps or wraps, and no repository needs an error path just
// to build a parameter.
type Num4 struct{ decimal.Decimal }

// Num8 is Num4 at 8 decimals.
type Num8 struct{ decimal.Decimal }

// N4 wraps d for a scale-4 column.
func N4(d decimal.Decimal) Num4 { return Num4{d} }

// N8 wraps d for a scale-8 column.
func N8(d decimal.Decimal) Num8 { return Num8{d} }

// N4Ptr wraps an optional decimal for a nullable scale-4 column.
func N4Ptr(d *decimal.Decimal) *Num4 {
	if d == nil {
		return nil
	}
	v := Num4{*d}
	return &v
}

// N8Ptr wraps an optional decimal for a nullable scale-8 column.
func N8Ptr(d *decimal.Decimal) *Num8 {
	if d == nil {
		return nil
	}
	v := Num8{*d}
	return &v
}

// Value implements driver.Valuer: the stored integer.
func (d Num4) Value() (driver.Value, error) {
	n, err := NewFixed4(d.Decimal)
	if err != nil {
		return nil, err
	}
	return int64(n), nil
}

// Scan implements sql.Scanner: it reads the stored integer back. Anything but an
// integer (a float from a SUM written without a CAST, text) is refused rather than
// guessed at.
func (d *Num4) Scan(src any) error {
	n, err := storedInt(src)
	if err != nil {
		return err
	}
	d.Decimal = Fixed4(n).Decimal()
	return nil
}

// Value implements driver.Valuer: the stored integer.
func (d Num8) Value() (driver.Value, error) {
	n, err := NewFixed8(d.Decimal)
	if err != nil {
		return nil, err
	}
	return int64(n), nil
}

// Scan implements sql.Scanner.
func (d *Num8) Scan(src any) error {
	n, err := storedInt(src)
	if err != nil {
		return err
	}
	d.Decimal = Fixed8(n).Decimal()
	return nil
}

func storedInt(src any) (int64, error) {
	n, ok := src.(int64)
	if !ok {
		return 0, fmt.Errorf("scaled: cannot scan %T into a scaled decimal (want the stored integer)", src)
	}
	return n, nil
}

// Dec returns the decimal of an optional Num4.
func (d *Num4) Dec() *decimal.Decimal {
	if d == nil {
		return nil
	}
	v := d.Decimal
	return &v
}

// Dec returns the decimal of an optional Num8.
func (d *Num8) Dec() *decimal.Decimal {
	if d == nil {
		return nil
	}
	v := d.Decimal
	return &v
}

// OptDec4 reads a scale-4 column the driver returned as an untyped value (a
// column behind a LEFT JOIN, which sqlc reads as interface{}): nil is NULL.
func OptDec4(v any) (*decimal.Decimal, error) {
	if v == nil {
		return nil, nil
	}
	var n Num4
	if err := n.Scan(v); err != nil {
		return nil, err
	}
	return n.Dec(), nil
}

// OptDec8 is OptDec4 at 8 decimals.
func OptDec8(v any) (*decimal.Decimal, error) {
	if v == nil {
		return nil, nil
	}
	var n Num8
	if err := n.Scan(v); err != nil {
		return nil, err
	}
	return n.Dec(), nil
}
