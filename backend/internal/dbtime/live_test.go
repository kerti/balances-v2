package dbtime_test

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// Instant and Date against a real Postgres through database/sql and pgx's
// stdlib driver: what goes in at any offset and precision comes back as the same
// UTC instant (to Postgres' microsecond), NULL stays NULL, and a Date is the day
// written whatever zone the session reads it in.
//
// covers: INV-INTEGRITY-05, INV-INTEGRITY-06
func TestLivePostgres_InstantAndDateRoundTrip(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()

	conn, err := tdb.Pool.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	// The temp tables (and the session zone) live on this session: discard it
	// rather than return it to the shared pool, or a later test inherits them.
	defer func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}()

	for _, stmt := range []string{
		`CREATE TEMP TABLE moment (id int PRIMARY KEY, at timestamptz, day date)`,
		// A session zone that is not UTC: the instant must still come back as itself.
		`SET TIME ZONE 'Asia/Jakarta'`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	wib := time.FixedZone("WIB", 7*3600)
	cases := []struct {
		name string
		at   dbtime.Instant
		day  dbtime.Date
	}{
		{"whole second at +07:00", dbtime.NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 0, wib)), dbtime.NewDate(time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC))},
		{"microseconds", dbtime.NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_000, time.UTC)), dbtime.NewDate(time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC))},
		{"the month boundary just before midnight UTC", dbtime.NewInstant(time.Date(2026, 4, 30, 23, 59, 59, 999_999_000, time.UTC)), dbtime.NewDate(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))},
		{"a leap day", dbtime.NewInstant(time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)), dbtime.NewDate(time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC))},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := conn.ExecContext(ctx, `INSERT INTO moment (id, at, day) VALUES ($1, $2, $3)`, i, tc.at, tc.day); err != nil {
				t.Fatalf("insert: %v", err)
			}
			var gotAt dbtime.Instant
			var gotDay dbtime.Date
			if err := conn.QueryRowContext(ctx, `SELECT at, day FROM moment WHERE id = $1`, i).Scan(&gotAt, &gotDay); err != nil {
				t.Fatalf("select: %v", err)
			}
			if gotAt != tc.at {
				t.Errorf("instant = %+v, want %+v", gotAt, tc.at)
			}
			if gotAt.Time.Location() != time.UTC {
				t.Errorf("location = %s, want UTC", gotAt.Time.Location())
			}
			if gotDay != tc.day {
				t.Errorf("date = %s, want %s", gotDay, tc.day)
			}
		})
	}

	t.Run("NULL", func(t *testing.T) {
		if _, err := conn.ExecContext(ctx, `INSERT INTO moment (id, at, day) VALUES (100, $1, NULL)`, dbtime.Instant{}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var at dbtime.Instant
		var day *dbtime.Date
		if err := conn.QueryRowContext(ctx, `SELECT at, day FROM moment WHERE id = 100`).Scan(&at, &day); err != nil {
			t.Fatalf("select: %v", err)
		}
		if at.Valid || day != nil {
			t.Errorf("NULL read back as (%+v, %v)", at, day)
		}
	})

	t.Run("a nanosecond instant is stored at Postgres' microsecond", func(t *testing.T) {
		in := dbtime.NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_789, time.UTC))
		if _, err := conn.ExecContext(ctx, `INSERT INTO moment (id, at) VALUES (101, $1)`, in); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var got dbtime.Instant
		if err := conn.QueryRowContext(ctx, `SELECT at FROM moment WHERE id = 101`).Scan(&got); err != nil {
			t.Fatalf("select: %v", err)
		}
		if want := dbtime.NewInstant(in.Time.Truncate(time.Microsecond)); got != want {
			t.Errorf("read back %+v, want %+v", got, want)
		}
	})
}
