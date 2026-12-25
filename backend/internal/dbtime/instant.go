// Package dbtime holds the repo-owned Date and Instant types (ADR-0060 R3).
//
// database/sql cannot scan text into time.Time, and SQLite's STRICT tables
// forbid the declared types (DATE, TIMESTAMP) that make a driver do it, so the
// column types are ours: they scan whatever the driver hands back, normalise
// it, and write one form. Their parsers accept any RFC 3339 offset and precision
// (an old Backup's `+07:00` and microseconds); what they write is one form.
//
// On Postgres, Instant normalises the form (UTC) but keeps full precision.
// Truncation to the millisecond starts with the swap (#1076, ruled 2026-12-24),
// so the M10 alphas' Backups lose nothing; Truncated is the helper the swap
// calls.
package dbtime

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

// Instant is a moment in time, always UTC. Valid is false for SQL NULL and JSON
// null. It is a struct (not a pointer) so a nullable column and a NOT NULL one
// share one Go type and one sqlc override.
type Instant struct {
	Time  time.Time
	Valid bool
}

// NewInstant is the instant t, normalised to UTC.
func NewInstant(t time.Time) Instant {
	return Instant{Time: t.UTC(), Valid: true}
}

// instantLayouts are the forms Scan and UnmarshalJSON accept: RFC 3339 at any
// offset and fractional precision (Go's parser reads a fraction even where the
// layout names none), and Postgres' own text form for a timestamptz read as text.
var instantLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z07",
}

func parseInstant(s string) (time.Time, error) {
	var firstErr error
	for _, layout := range instantLayouts {
		t, err := time.Parse(layout, s)
		if err == nil {
			return t.UTC(), nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return time.Time{}, fmt.Errorf("dbtime: %q is not an RFC 3339 instant: %w", s, firstErr)
}

// Scan implements sql.Scanner. It takes the time.Time pgx's stdlib driver
// returns for a timestamptz and, after the swap, the text SQLite stores.
func (i *Instant) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*i = Instant{}
		return nil
	case time.Time:
		*i = NewInstant(v)
		return nil
	case string:
		return i.scanText(v)
	case []byte:
		return i.scanText(string(v))
	default:
		return fmt.Errorf("dbtime: cannot scan %T into an Instant", src)
	}
}

func (i *Instant) scanText(s string) error {
	t, err := parseInstant(s)
	if err != nil {
		return err
	}
	*i = NewInstant(t)
	return nil
}

// Value implements driver.Valuer: the instant in UTC at the precision it holds,
// or nil for NULL. On Postgres the driver encodes the time.Time itself.
func (i Instant) Value() (driver.Value, error) {
	if !i.Valid {
		return nil, nil
	}
	return i.Time.UTC(), nil
}

// Truncated is the instant cut down to the millisecond, never rounded up. It is
// what an instant becomes on write from the swap on (R3). Equal instants stay
// equal under it; the only instants it merges are two inside one millisecond.
func (i Instant) Truncated() Instant {
	if !i.Valid {
		return i
	}
	return Instant{Time: i.Time.UTC().Truncate(time.Millisecond), Valid: true}
}

// MarshalJSON writes RFC 3339 with the fraction's trailing zeros trimmed, in UTC
// (`Z`), the form pgtype.Timestamptz wrote, so the wire and the Backup are
// unchanged (INV-BACKUP-11); null for NULL.
func (i Instant) MarshalJSON() ([]byte, error) {
	if !i.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(i.Time.UTC().Format(time.RFC3339Nano))
}

// UnmarshalJSON reads null or an RFC 3339 string at any offset and precision.
func (i *Instant) UnmarshalJSON(b []byte) error {
	var s *string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == nil {
		*i = Instant{}
		return nil
	}
	return i.scanText(*s)
}
