package repo

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

func day(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// checkAsOfInMonth is the whole of the as-of rule: a date passes only when it
// sits in the calendar month of year_month, which is first-of-month. The month
// boundaries and the year boundary are the cases a Postgres-side date_trunc and
// this check must agree on.
//
// covers: INV-SNAPSHOTS-01
func TestCheckAsOfInMonth(t *testing.T) {
	d := func(y int, m time.Month, dd int) *time.Time { t := day(y, m, dd); return &t }
	zone := time.FixedZone("WIB", 7*3600)
	jakartaLateNight := time.Date(2026, time.May, 31, 23, 30, 0, 0, zone)
	jakartaEarly := time.Date(2026, time.June, 1, 0, 30, 0, 0, zone)

	cases := []struct {
		name  string
		month time.Time
		asOf  *time.Time
		want  error
	}{
		{"nil passes", day(2026, time.May, 1), nil, nil},
		{"first day", day(2026, time.May, 1), d(2026, time.May, 1), nil},
		{"last day of a 31-day month", day(2026, time.May, 1), d(2026, time.May, 31), nil},
		{"last day of a 30-day month", day(2026, time.April, 1), d(2026, time.April, 30), nil},
		{"leap day", day(2028, time.February, 1), d(2028, time.February, 29), nil},
		{"last day of February", day(2026, time.February, 1), d(2026, time.February, 28), nil},
		{"the day before the month", day(2026, time.May, 1), d(2026, time.April, 30), ErrSnapshotDateOutsideMonth},
		{"the first of the next month", day(2026, time.May, 1), d(2026, time.June, 1), ErrSnapshotDateOutsideMonth},
		{"December into January", day(2026, time.December, 1), d(2027, time.January, 1), ErrSnapshotDateOutsideMonth},
		{"January against the December before", day(2027, time.January, 1), d(2026, time.December, 31), ErrSnapshotDateOutsideMonth},
		{"the same month, another year", day(2026, time.May, 1), d(2025, time.May, 15), ErrSnapshotDateOutsideMonth},
		{"a date is the day written, whatever the zone: 23:30 on the 31st", day(2026, time.May, 1), &jakartaLateNight, nil},
		{"a date is the day written, whatever the zone: 00:30 on the 1st", day(2026, time.May, 1), &jakartaEarly, ErrSnapshotDateOutsideMonth},
		{"a year_month that is not first-of-month never matches", day(2026, time.May, 15), d(2026, time.May, 15), ErrSnapshotDateOutsideMonth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkAsOfInMonth(tc.month, tc.asOf); !errors.Is(got, tc.want) {
				t.Errorf("checkAsOfInMonth = %v, want %v", got, tc.want)
			}
		})
	}
}

// monthTaken: a row read means the month is taken; no row means free; any other
// error is the read's own failure, wrapped and unclassified.
//
// covers: INV-SNAPSHOTS-02
func TestMonthTaken(t *testing.T) {
	if err := monthTaken("op", nil); !errors.Is(err, ErrSnapshotMonthExists) {
		t.Errorf("a found row: %v, want ErrSnapshotMonthExists", err)
	}
	if err := monthTaken("op", sql.ErrNoRows); err != nil {
		t.Errorf("no row: %v, want nil", err)
	}
	if err := monthTaken("op", fmt.Errorf("wrapped: %w", sql.ErrNoRows)); err != nil {
		t.Errorf("a wrapped no-rows: %v, want nil", err)
	}
	boom := errors.New("connection reset")
	if err := monthTaken("op", boom); !errors.Is(err, boom) || errors.Is(err, ErrSnapshotMonthExists) {
		t.Errorf("another error: %v, want it wrapped and not ErrSnapshotMonthExists", err)
	}
}

// codedError stands in for the driver's error: the classifier reads only its
// extended result code.
type codedError struct{ code int }

func (e *codedError) Error() string { return fmt.Sprintf("constraint failed (%d)", e.code) }
func (e *codedError) Code() int     { return e.code }

// A constraint violation that reaches the write's error mapping is not guessed
// into a 409 or a 400: it comes out wrapped and still classifiable, which the
// HTTP layer answers as a 500. Only "no row" is a repo sentinel.
//
// covers: INV-INTEGRITY-07
func TestMapSnapshotWriteErr_NeverGuessesAConstraint(t *testing.T) {
	for name, driverErr := range map[string]error{
		"unique":      &codedError{2067},
		"check":       &codedError{275},
		"foreign key": &codedError{787},
	} {
		t.Run(name, func(t *testing.T) {
			got := mapSnapshotWriteErr("create asset snapshot", driverErr)
			for _, sentinel := range []error{ErrSnapshotMonthExists, ErrSnapshotDateOutsideMonth, ErrNotFound} {
				if errors.Is(got, sentinel) {
					t.Errorf("mapped to %v", sentinel)
				}
			}
			if dberr.Classify(got) == dberr.KindOther {
				t.Errorf("the wrapped error lost its classification: %v", got)
			}
		})
	}
	if err := mapSnapshotWriteErr("op", sql.ErrNoRows); !errors.Is(err, ErrNotFound) {
		t.Errorf("no rows: %v, want ErrNotFound", err)
	}
}

// The displaced Snapshot's deleted_at and its replacement's created_at are one
// instant, and archivedWith finds the pair by equality. The pair still matches
// once both are truncated to the millisecond (the write rule), at any
// offset it was read in, and a pair a full millisecond apart still does not.
//
// covers: INV-INTEGRITY-05
func TestArchivedWith_SurvivesTruncation(t *testing.T) {
	at := time.Date(2026, time.March, 10, 9, 0, 0, 123_456_000, time.UTC)
	zone := time.FixedZone("WIB", 7*3600)

	displaced := newSnapshotSlot(uuid.New(), day(2026, time.March, 1), dbtime.NewInstant(at), dbtime.NewInstant(at.In(zone)))
	replacement := dbtime.NewInstant(at)
	if !displaced.archivedWith(replacement) {
		t.Fatal("an equal pair does not match before truncation")
	}

	truncated := newSnapshotSlot(displaced.position, displaced.month, displaced.created.Truncated(), displaced.deleted.Truncated())
	if !truncated.archivedWith(replacement.Truncated()) {
		t.Error("an equal pair stopped matching after truncation")
	}

	apart := dbtime.NewInstant(at.Add(2 * time.Millisecond))
	if truncated.archivedWith(apart.Truncated()) {
		t.Error("a pair two milliseconds apart matched")
	}
}
