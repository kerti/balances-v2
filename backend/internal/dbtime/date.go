package dbtime

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

// DateLayout is the one form a Date is stored in: YYYY-MM-DD.
const DateLayout = "2006-01-02"

// Date is a calendar day with no time of day and no zone, held as midnight UTC.
// A nullable date column is a *Date (nil is NULL).
type Date struct {
	time.Time
}

// NewDate is the calendar day t falls on in t's own location: the zone is not
// converted, because a date has none.
func NewDate(t time.Time) Date {
	y, m, d := t.Date()
	return Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}
}

// parseDate takes YYYY-MM-DD, or a timestamp whose date part is the day (a
// Backup writes a date column as midnight RFC 3339). The day is the one written;
// an offset is not applied.
func parseDate(s string) (Date, error) {
	if t, err := time.Parse(DateLayout, s); err == nil {
		return NewDate(t), nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return Date{}, fmt.Errorf("dbtime: %q is not a YYYY-MM-DD date", s)
	}
	return NewDate(t), nil
}

// Scan implements sql.Scanner. NULL is not accepted: a nullable date column is
// scanned into a *Date, which database/sql leaves nil for NULL.
func (d *Date) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		*d = NewDate(v)
		return nil
	case string:
		got, err := parseDate(v)
		if err != nil {
			return err
		}
		*d = got
		return nil
	case []byte:
		return d.Scan(string(v))
	default:
		return fmt.Errorf("dbtime: cannot scan %T into a Date", src)
	}
}

// Value implements driver.Valuer: YYYY-MM-DD.
func (d Date) Value() (driver.Value, error) {
	return d.Format(DateLayout), nil
}

// String is YYYY-MM-DD.
func (d Date) String() string {
	return d.Format(DateLayout)
}

// MarshalJSON writes midnight UTC as RFC 3339, what a time.Time date column
// marshalled to, so the wire and the Backup are unchanged (INV-BACKUP-11).
func (d Date) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Format(time.RFC3339))
}

// UnmarshalJSON reads YYYY-MM-DD or an RFC 3339 timestamp; JSON null leaves d
// unchanged, as it does a time.Time.
func (d *Date) UnmarshalJSON(b []byte) error {
	if string(b) == "null" { // a no-op, as for time.Time
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	return d.Scan(s)
}

// DatePtr is the day of an optional time (a nullable date column's parameter).
func DatePtr(t *time.Time) *Date {
	if t == nil {
		return nil
	}
	d := NewDate(*t)
	return &d
}

// TimePtr is the midnight-UTC time of an optional Date (nil stays nil).
func TimePtr(d *Date) *time.Time {
	if d == nil {
		return nil
	}
	t := d.Time
	return &t
}

// NewDatePtr is NewDate for a parameter sqlc typed as optional.
func NewDatePtr(t time.Time) *Date {
	d := NewDate(t)
	return &d
}

// OptDate reads a date column the driver returned as an untyped value (a column
// behind a LEFT JOIN, which sqlc reads as interface{}): nil is NULL.
func OptDate(v any) (*time.Time, error) {
	if v == nil {
		return nil, nil
	}
	var d Date
	if err := d.Scan(v); err != nil {
		return nil, err
	}
	t := d.Time
	return &t, nil
}
