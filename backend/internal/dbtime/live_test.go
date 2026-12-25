package dbtime_test

import (
	"context"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

// Instant and Date against a real SQLite file through database/sql and the
// modernc driver, in a STRICT table carrying the baseline's own CHECK forms: what
// goes in at any offset and precision comes back as the same UTC instant at the
// millisecond, NULL stays NULL, and a Date is the day written.
//
// covers: INV-INTEGRITY-05, INV-INTEGRITY-06
func TestLiveSQLite_InstantAndDateRoundTrip(t *testing.T) {
	pool, err := dbconn.Open(t.TempDir() + "/live.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = pool.Close() }()
	ctx := context.Background()

	if _, err := pool.ExecContext(ctx, `CREATE TABLE moment (
		id  INTEGER PRIMARY KEY,
		at  TEXT CHECK (at IS NULL OR strftime('%Y-%m-%dT%H:%M:%fZ', at) = at),
		day TEXT CHECK (day IS NULL OR date(day) = day)
	) STRICT`); err != nil {
		t.Fatalf("create: %v", err)
	}

	wib := time.FixedZone("WIB", 7*3600)
	day := func(y int, m time.Month, d int) dbtime.Date {
		return dbtime.NewDate(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
	}
	cases := []struct {
		name     string
		at       dbtime.Instant
		day      dbtime.Date
		wantText string
	}{
		{"whole second at +07:00", dbtime.NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 0, wib)), day(2026, 3, 31), "2026-03-31T10:30:15.000Z"},
		{"microseconds are truncated", dbtime.NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_000, time.UTC)), day(2026, 2, 28), "2026-03-31T17:30:15.123Z"},
		{"the month boundary just before midnight UTC", dbtime.NewInstant(time.Date(2026, 4, 30, 23, 59, 59, 999_999_000, time.UTC)), day(2026, 5, 1), "2026-04-30T23:59:59.999Z"},
		{"a leap day", dbtime.NewInstant(time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)), day(2028, 2, 29), "2028-02-29T00:00:00.000Z"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.ExecContext(ctx, `INSERT INTO moment (id, at, day) VALUES (?1, ?2, ?3)`, i, tc.at, tc.day); err != nil {
				t.Fatalf("insert: %v", err)
			}
			var gotAt dbtime.Instant
			var gotDay dbtime.Date
			if err := pool.QueryRowContext(ctx, `SELECT at, day FROM moment WHERE id = ?1`, i).Scan(&gotAt, &gotDay); err != nil {
				t.Fatalf("select: %v", err)
			}
			if gotAt != tc.at.Truncated() {
				t.Errorf("instant = %+v, want %+v", gotAt, tc.at.Truncated())
			}
			if gotAt.Time.Location() != time.UTC {
				t.Errorf("location = %s, want UTC", gotAt.Time.Location())
			}
			if gotDay != tc.day {
				t.Errorf("date = %s, want %s", gotDay, tc.day)
			}
			var text, dayText string
			if err := pool.QueryRowContext(ctx, `SELECT at, day FROM moment WHERE id = ?1`, i).Scan(&text, &dayText); err != nil {
				t.Fatalf("select text: %v", err)
			}
			if text != tc.wantText {
				t.Errorf("stored text = %q, want %q", text, tc.wantText)
			}
			if dayText != tc.day.String() {
				t.Errorf("stored day = %q, want %q", dayText, tc.day.String())
			}
		})
	}

	t.Run("NULL", func(t *testing.T) {
		if _, err := pool.ExecContext(ctx, `INSERT INTO moment (id, at, day) VALUES (100, ?1, NULL)`, dbtime.Instant{}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var at dbtime.Instant
		var day *dbtime.Date
		if err := pool.QueryRowContext(ctx, `SELECT at, day FROM moment WHERE id = 100`).Scan(&at, &day); err != nil {
			t.Fatalf("select: %v", err)
		}
		if at.Valid || day != nil {
			t.Errorf("NULL read back as (%+v, %v)", at, day)
		}
	})

	// Text order is time order only because every instant has the same width: the
	// reason a fixed form is stored, and what every ORDER BY and MAX() relies on.
	t.Run("text order is time order", func(t *testing.T) {
		if _, err := pool.ExecContext(ctx, `DELETE FROM moment`); err != nil {
			t.Fatal(err)
		}
		at := []time.Time{
			time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 1, 1, 0, 0, 0, 1_000_000, time.UTC),
			time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC),
			time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		}
		for i := len(at) - 1; i >= 0; i-- { // inserted newest first
			if _, err := pool.ExecContext(ctx, `INSERT INTO moment (id, at) VALUES (?1, ?2)`, i, dbtime.NewInstant(at[i])); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := pool.QueryContext(ctx, `SELECT at FROM moment ORDER BY at`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for i := 0; rows.Next(); i++ {
			var got dbtime.Instant
			if err := rows.Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !got.Time.Equal(at[i]) {
				t.Errorf("row %d = %s, want %s", i, got.Time, at[i])
			}
		}
	})

	// The CHECK is real: a form that is not the stored one is refused, which is why
	// Value is the only writer.
	t.Run("the column refuses a bare second", func(t *testing.T) {
		if _, err := pool.ExecContext(ctx, `INSERT INTO moment (id, at) VALUES (200, '2026-03-31T10:30:15Z')`); err == nil {
			t.Error("a second-precision instant was accepted by the column CHECK")
		}
	})
}
