package repo

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The two rules a Snapshot write must satisfy before it reaches the database are
// checked here, in Go, on every engine (ADR-0060 R5). SQLite's errors carry no
// constraint name, and the repo never matches a name or a message. The constraints stay in the schema as the
// backstop: a violation that gets past these checks is a bug or a race, and it
// is a 500, never a guessed 409 or 400 (dberr classifies it, nothing maps it).

// checkAsOfInMonth is the rule behind `<table>_as_of_in_month` (migration
// 00003): a Snapshot's as_of_date, when it has one, falls in the calendar month
// of its year_month. A nil as_of_date always passes. Callers return the error
// as is: ErrSnapshotDateOutsideMonth (400).
func checkAsOfInMonth(yearMonth time.Time, asOf *time.Time) error {
	if asOf == nil {
		return nil
	}
	ay, am, _ := asOf.Date()
	y, m, d := yearMonth.Date()
	// year_month is stored first-of-month, and the CHECK compares the as_of
	// date's month start to it, so a year_month that is not first-of-month fails
	// it too.
	if ay != y || am != m || d != 1 {
		return ErrSnapshotDateOutsideMonth
	}
	return nil
}

// monthTaken folds the read of a position's live Snapshot at one month into the
// rule behind the partial unique index `<table>_<position>_year_month_idx`: at
// most one live Snapshot per (position, month). err is what the GetXSnapshotAtMonth
// read returned, inside the same transaction as the insert that follows; a row
// means the month is taken (ErrSnapshotMonthExists, 409), no row means it is
// free. A soft-deleted Snapshot is not live, so it does not count, which is what
// lets delete-then-recreate work. Another writer cannot win the race
// between this read and the insert: BEGIN IMMEDIATE serialises the writers, so
// the constraint is only a backstop.
func monthTaken(op string, err error) error {
	switch {
	case err == nil:
		return ErrSnapshotMonthExists
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("%s: %w", op, err)
	}
}
