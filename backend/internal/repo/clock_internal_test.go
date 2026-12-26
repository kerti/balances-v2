package repo

import (
	"context"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

func stamp(t time.Time) dbtime.Instant { return dbtime.NewInstant(t) }

// TestNeedsRegen_EqualityIsStale: instants are coarse (ADR-0060 R3), so a report
// generated in the same instant as an input write may predate that write by
// nanoseconds the stored value cannot show. A materialized row is fresh only when
// it is strictly newer than the input watermark; equal counts as stale, at worst
// one extra regeneration. A household with no inputs (the watermark is the epoch
// constant) is never stale on this account.
//
// covers: INV-STALENESS-01
func TestNeedsRegen_EqualityIsStale(t *testing.T) {
	month := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	version := reportEngineVersion
	watermark := time.Date(2026, time.March, 10, 9, 0, 0, 123000000, time.UTC)
	reports := []monthlyReportData{{yearMonth: month}}
	existing := func(generated dbtime.Instant) []db.MonthlyReport {
		return []db.MonthlyReport{{YearMonth: dbtime.NewDate(month), GeneratedAt: generated, EngineVersion: &version}}
	}

	cases := []struct {
		name      string
		generated dbtime.Instant
		watermark time.Time
		want      bool
	}{
		{"generated after the watermark is fresh", stamp(watermark.Add(time.Millisecond)), watermark, false},
		{"generated at the watermark's instant is stale", stamp(watermark), watermark, true},
		{"generated before the watermark is stale", stamp(watermark.Add(-time.Millisecond)), watermark, true},
		{"a missing generated_at is stale", dbtime.Instant{}, watermark, true},
		{"no inputs (epoch watermark) is fresh", stamp(watermark), time.Unix(0, 0).UTC(), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := needsRegen(reports, existing(c.generated), stamp(c.watermark)); got != c.want {
				t.Errorf("needsRegen = %v, want %v", got, c.want)
			}
		})
	}
}

// TestCurrentMonth_UserZoneAtTheAppClock: the report engine's and the Tags page's
// "this month" is one function: the first of the month containing the app's
// clock in the requesting User's zone. A fake clock on a month boundary pins it
// for a zone ahead of UTC, one behind, and an unknown one (UTC fallback).
//
// covers: INV-TAGS-08
func TestCurrentMonth_UserZoneAtTheAppClock(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	user := testutil.CreateHouseholdWithUser(t, q, "Alice")
	ctx := identity.WithUser(context.Background(), user)

	cases := []struct {
		zone string
		at   time.Time
		want time.Time
	}{
		{"Asia/Jakarta", time.Date(2026, time.January, 31, 16, 59, 59, 0, time.UTC), time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)},
		{"Asia/Jakarta", time.Date(2026, time.January, 31, 17, 0, 0, 0, time.UTC), time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)},
		{"America/Los_Angeles", time.Date(2026, time.February, 1, 7, 59, 59, 0, time.UTC), time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)},
		{"America/Los_Angeles", time.Date(2026, time.February, 1, 8, 0, 0, 0, time.UTC), time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)},
		{"Mars/Olympus_Mons", time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		t.Run(c.zone+" "+c.at.Format(time.RFC3339), func(t *testing.T) {
			if _, err := tdb.Pool.ExecContext(ctx, "UPDATE users SET time_zone = ?1 WHERE id = ?2", c.zone, user.ID); err != nil {
				t.Fatalf("set zone: %v", err)
			}
			at := c.at
			r := NewMonthlyReportRepo(tdb.Pool, WithClock(func() time.Time { return at }))
			got, err := r.currentMonth(ctx, user.ID)
			if err != nil {
				t.Fatalf("currentMonth: %v", err)
			}
			if !got.Equal(c.want) {
				t.Errorf("currentMonth = %s, want %s", got.Format("2006-01-02"), c.want.Format("2006-01-02"))
			}
		})
	}
}
