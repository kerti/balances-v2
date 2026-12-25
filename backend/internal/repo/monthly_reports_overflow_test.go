package repo_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/errs"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// A materialised monthly_reports figure is a sum of capped inputs, so a Household
// holding enough positions near the 12-digit input cap can exceed the figure's own
// 14-digit range (ADR-0060 R1: ruled, a 500 for that Household's reports, never a
// wrapped or rounded figure). 100 positions at the cap still fit; the 101st does
// not. The failure is the report's, not a client error: it is not the 422
// VALUE_OUT_OF_RANGE sentinel (the user's last edit was valid), and it stores
// nothing (raw COUNT(*)), so the report reads again as soon as an input is edited.
//
// covers: INV-FINANCE-43
func TestMonthlyReportRepo_figureOverflowFailsTheRegenerationAndStoresNothing(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	aliceCtx := identity.WithUser(context.Background(), alice)
	jan := ymUTC(2026, time.January)
	const atTheCap = "999999999999.9999"

	snapshotIDs := make([]uuid.UUID, 0, 101)
	addPosition := func(month time.Time) {
		acct := createAsset(t, q, alice.HouseholdID, &alice.ID, nil, "joint")
		snapshotIDs = append(snapshotIDs, createAssetSnapshot(t, q, alice.HouseholdID, acct, month, atTheCap))
	}
	for i := 0; i < 100; i++ {
		addPosition(jan)
	}

	rawReports := func() int {
		t.Helper()
		var n int
		if err := tdb.Pool.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM monthly_reports WHERE household_id = ?1`, alice.HouseholdID).Scan(&n); err != nil {
			t.Fatalf("count reports: %v", err)
		}
		return n
	}

	r := repo.NewMonthlyReportRepo(tdb.Pool)

	t.Run("100 positions at the cap fit the figure's range", func(t *testing.T) {
		rows, err := r.ListReports(aliceCtx)
		if err != nil {
			t.Fatalf("ListReports: %v", err)
		}
		want := decimal.RequireFromString("99999999999999.9900") // 100 x 999999999999.9999
		if len(rows) == 0 || !rows[0].NwTotal.Equal(want) {
			t.Fatalf("nw_total of the first month: want %s, got %v", want, rows)
		}
		if rawReports() == 0 {
			t.Fatal("the reports should be materialised")
		}
	})

	// The cached months are read raw: ListReports would regenerate, hiding whether
	// the failed regeneration touched them.
	type cachedRow struct{ month, nwTotal, generatedAt string }
	cached := func() []cachedRow {
		t.Helper()
		rows, err := tdb.Pool.QueryContext(context.Background(),
			`SELECT year_month, nw_total, generated_at FROM monthly_reports
			 WHERE household_id = ?1 ORDER BY year_month`, alice.HouseholdID)
		if err != nil {
			t.Fatalf("read cache: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var out []cachedRow
		for rows.Next() {
			var c cachedRow
			if err := rows.Scan(&c.month, &c.nwTotal, &c.generatedAt); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out = append(out, c)
		}
		return out
	}

	t.Run("a later month that overflows rolls the whole regeneration back: cached months survive unchanged", func(t *testing.T) {
		before := cached()
		if len(before) < 2 {
			t.Fatalf("want several materialised months, got %d", len(before))
		}
		// February carries January's 100 positions forward and adds the 101st, so
		// January regenerates fine (and is upserted first) before February fails.
		addPosition(ymUTC(2026, time.February))

		_, err := r.ListReports(aliceCtx)
		if !errors.Is(err, repo.ErrReportFigureOverflow) {
			t.Fatalf("ListReports: want ErrReportFigureOverflow, got %v", err)
		}
		if err := r.RebuildAll(aliceCtx); !errors.Is(err, repo.ErrReportFigureOverflow) {
			t.Fatalf("RebuildAll: want ErrReportFigureOverflow, got %v", err)
		}
		after := cached()
		if len(after) != len(before) {
			t.Fatalf("cached months: want %d to survive, got %d", len(before), len(after))
		}
		for i := range before {
			if before[i] != after[i] {
				t.Errorf("cached month %d changed across the failed regeneration: before %+v, after %+v", i, before[i], after[i])
			}
		}
	})

	t.Run("an overflow with no earlier cache fails and stores nothing", func(t *testing.T) {
		// Start from an empty cache so "nothing stored" is observable.
		if _, err := tdb.Pool.ExecContext(context.Background(), `DELETE FROM monthly_reports WHERE household_id = ?1`, alice.HouseholdID); err != nil {
			t.Fatalf("clear cache: %v", err)
		}
		rows, err := r.ListReports(aliceCtx)
		if err == nil {
			t.Fatalf("want an error, got %d rows", len(rows))
		}
		if !errors.Is(err, repo.ErrReportFigureOverflow) {
			t.Errorf("want ErrReportFigureOverflow, got %v", err)
		}
		if errors.Is(err, errs.ErrValueOutOfRange) {
			t.Errorf("a report overflow must not read as a client 422: %v", err)
		}
		if n := rawReports(); n != 0 {
			t.Errorf("reports stored: want 0, got %d", n)
		}

		// A forced rebuild and a single-month rebuild fail the same way.
		if err := r.RebuildAll(aliceCtx); !errors.Is(err, repo.ErrReportFigureOverflow) {
			t.Errorf("RebuildAll: want ErrReportFigureOverflow, got %v", err)
		}
		if n := rawReports(); n != 0 {
			t.Errorf("reports stored after RebuildAll: want 0, got %d", n)
		}
	})

	t.Run("editing an input clears it", func(t *testing.T) {
		if _, err := tdb.Pool.ExecContext(context.Background(),
			`UPDATE asset_snapshots SET amount = 0, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = ?1`, snapshotIDs[len(snapshotIDs)-1]); err != nil {
			t.Fatalf("edit: %v", err)
		}
		if _, err := r.ListReports(aliceCtx); err != nil {
			t.Fatalf("ListReports after the edit: %v", err)
		}
	})
}
