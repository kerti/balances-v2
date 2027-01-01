package repo_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// steppingClock is a clock that starts at a fixed instant and moves one second
// on every reading, so each unit of work has its own instant and "this month" is
// pinned to the month of the start.
func steppingClock(start time.Time) repo.Option {
	at := start
	return repo.WithClock(func() time.Time {
		at = at.Add(time.Second)
		return at
	})
}

func wantFigure(t *testing.T, name string, got *scaled.Num4, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s is nil, want %d", name, want)
	}
	if !got.Equal(decimal.NewFromInt(want)) {
		t.Errorf("%s = %s, want %d", name, got, want)
	}
}

// TestMonthlyReportRepo_DatedInputsInTheLatestMonth: Income and Investment
// Transactions carry a full date, not a month, so a write dated after the 1st of
// the latest report month must move the watermark like any other (#1120).
//
// covers: INV-STALENESS-05
func TestMonthlyReportRepo_DatedInputsInTheLatestMonth(t *testing.T) {
	feb, mar := ymUTC(2026, time.February), ymUTC(2026, time.March)
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }

	type fixture struct {
		ctx     context.Context
		reports *repo.MonthlyReportRepo
		income  *repo.IncomeRepo
		inv     *repo.InvestmentRepo
		stock   uuid.UUID
	}
	setup := func(t *testing.T) fixture {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
		ctx := identity.WithUser(context.Background(), alice)
		// The rows testutil and the helpers stamp with the wall clock must not be
		// newer than the reports, so every seeded instant is put in the past below.
		clock := steppingClock(time.Date(2026, time.March, 31, 9, 0, 0, 0, time.UTC))

		acct := createAsset(t, q, alice.HouseholdID, &alice.ID, nil, "joint")
		_ = createAssetSnapshot(t, q, alice.HouseholdID, acct, feb, "100")
		_ = createAssetSnapshot(t, q, alice.HouseholdID, acct, mar, "100")
		for _, table := range []string{"households", "assets", "asset_snapshots"} {
			if _, err := tdb.Pool.ExecContext(ctx, "UPDATE "+table+" SET updated_at = ?1",
				"2026-02-01T00:00:00.000Z"); err != nil {
				t.Fatalf("backdate %s: %v", table, err)
			}
		}
		inv := repo.NewInvestmentRepo(tdb.Pool, clock)
		stock, err := inv.CreateStock(ctx, repo.CreateStockParams{
			DisplayName: "BBCA", OwnershipType: "joint", NativeCurrency: "IDR", Ticker: "BBCA", Exchange: "IDX",
			RiskProfile: "medium",
		})
		if err != nil {
			t.Fatalf("CreateStock: %v", err)
		}
		return fixture{
			ctx: ctx, reports: repo.NewMonthlyReportRepo(tdb.Pool, clock),
			income: repo.NewIncomeRepo(tdb.Pool, clock), inv: inv, stock: stock.Investment.ID,
		}
	}
	march := func(t *testing.T, f fixture) db.MonthlyReport {
		t.Helper()
		rows, err := f.reports.ListReports(f.ctx)
		if err != nil {
			t.Fatalf("ListReports: %v", err)
		}
		return mustMonth(t, rows, mar)
	}
	salary := func(date time.Time, amount int64) repo.CreateIncomeParams {
		return repo.CreateIncomeParams{
			Date: date, Amount: decimal.NewFromInt(amount), Currency: "IDR", Category: "salary",
			OwnershipType: "joint", Regularity: "routine",
		}
	}
	edited := func(date time.Time, amount int64) repo.UpdateIncomeParams {
		return repo.UpdateIncomeParams{
			Date: date, Amount: decimal.NewFromInt(amount), Currency: "IDR", Category: "salary",
			OwnershipType: "joint", Regularity: "routine",
		}
	}

	for _, d := range []int{1, 2, 31} {
		date := day(time.March, d)
		t.Run("income dated "+date.Format("2 Jan"), func(t *testing.T) {
			f := setup(t)
			wantFigure(t, "income before", march(t, f).EarnedIncomeTotal, 0)

			inc, err := f.income.CreateIncome(f.ctx, salary(date, 30))
			if err != nil {
				t.Fatalf("CreateIncome: %v", err)
			}
			wantFigure(t, "income after create", march(t, f).EarnedIncomeTotal, 30)

			if _, err := f.income.UpdateIncome(f.ctx, inc.ID, edited(date, 45)); err != nil {
				t.Fatalf("UpdateIncome: %v", err)
			}
			wantFigure(t, "income after edit", march(t, f).EarnedIncomeTotal, 45)

			if err := f.income.DeleteIncome(f.ctx, inc.ID); err != nil {
				t.Fatalf("DeleteIncome: %v", err)
			}
			wantFigure(t, "income after delete", march(t, f).EarnedIncomeTotal, 0)
		})

		t.Run("transaction dated "+date.Format("2 Jan"), func(t *testing.T) {
			f := setup(t)
			wantFigure(t, "placement before", march(t, f).InvestmentPlacement, 0)

			price, qty5, amt50 := decimal.NewFromInt(10), decimal.NewFromInt(5), decimal.NewFromInt(50)
			txn, err := f.inv.CreateInvestmentTransaction(f.ctx, repo.CreateInvestmentTransactionParams{
				InvestmentID: f.stock, TransactionType: repo.TxnTypeBuy, TransactionDate: date, Currency: "IDR",
				Amount: &amt50, Quantity: &qty5, PricePerUnit: &price,
			})
			if err != nil {
				t.Fatalf("CreateInvestmentTransaction: %v", err)
			}
			wantFigure(t, "placement after create", march(t, f).InvestmentPlacement, 50)

			qty7, amt70 := decimal.NewFromInt(7), decimal.NewFromInt(70)
			if _, err := f.inv.UpdateInvestmentTransaction(f.ctx, repo.UpdateInvestmentTransactionParams{
				TransactionID: txn.ID, TransactionDate: date, Currency: "IDR",
				Amount: &amt70, Quantity: &qty7, PricePerUnit: &price,
			}); err != nil {
				t.Fatalf("UpdateInvestmentTransaction: %v", err)
			}
			wantFigure(t, "placement after edit", march(t, f).InvestmentPlacement, 70)

			if err := f.inv.DeleteInvestmentTransaction(f.ctx, txn.ID); err != nil {
				t.Fatalf("DeleteInvestmentTransaction: %v", err)
			}
			wantFigure(t, "placement after delete", march(t, f).InvestmentPlacement, 0)
		})
	}

	// An edit rewrites the date in place, so a row leaving the latest month for a
	// later one is only visible to a watermark with no upper bound on the date.
	t.Run("income moved past the latest month leaves it", func(t *testing.T) {
		f := setup(t)
		inc, err := f.income.CreateIncome(f.ctx, salary(day(time.March, 1), 30))
		if err != nil {
			t.Fatalf("CreateIncome: %v", err)
		}
		wantFigure(t, "income before the move", march(t, f).EarnedIncomeTotal, 30)
		if _, err := f.income.UpdateIncome(f.ctx, inc.ID, edited(day(time.April, 5), 30)); err != nil {
			t.Fatalf("UpdateIncome: %v", err)
		}
		wantFigure(t, "income after the move", march(t, f).EarnedIncomeTotal, 0)
	})

	t.Run("income dated past the latest month does not regenerate every read", func(t *testing.T) {
		f := setup(t)
		if _, err := f.income.CreateIncome(f.ctx, salary(day(time.April, 5), 30)); err != nil {
			t.Fatalf("CreateIncome: %v", err)
		}
		first := march(t, f)
		wantFigure(t, "income", first.EarnedIncomeTotal, 0)
		if second := march(t, f); !second.GeneratedAt.Time.Equal(first.GeneratedAt.Time) {
			t.Errorf("generated_at moved %s -> %s with no input change", first.GeneratedAt.Time, second.GeneratedAt.Time)
		}
	})
}

// TestMonthlyReportRepo_StampedBeforeTheInputsAreRead: generated_at is the
// instant before the inputs were loaded, not the instant of the write. A change
// committed between the two is then newer than the stamp and regenerates on the
// next read, where a stamp taken at the write would mark the report fresh
// without it (#1120). The clock here steps on every reading, so only the first
// reading of each call can equal the expected instant.
//
// covers: INV-STALENESS-06
func TestMonthlyReportRepo_StampedBeforeTheInputsAreRead(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	ctx := identity.WithUser(context.Background(), alice)
	acct := createAsset(t, q, alice.HouseholdID, &alice.ID, nil, "joint")
	_ = createAssetSnapshot(t, q, alice.HouseholdID, acct, ymUTC(2026, time.March), "100")

	var readings []time.Time
	at := time.Date(2026, time.March, 31, 9, 0, 0, 0, time.UTC)
	r := repo.NewMonthlyReportRepo(tdb.Pool, repo.WithClock(func() time.Time {
		at = at.Add(time.Second)
		readings = append(readings, at)
		return at
	}))

	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"read", func() error { _, err := r.ListReports(ctx); return err }},
		{"rebuild all", func() error { return r.RebuildAll(ctx) }},
		{"rebuild month", func() error { return r.RebuildMonth(ctx, ymUTC(2026, time.March)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			readings = nil
			if err := c.run(); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			rows, err := q.ListMonthlyReports(ctx, alice.HouseholdID)
			if err != nil {
				t.Fatalf("ListMonthlyReports: %v", err)
			}
			got := mustMonth(t, rows, ymUTC(2026, time.March)).GeneratedAt.Time
			if !got.Equal(readings[0]) {
				t.Errorf("generated_at = %s, want the first clock reading %s (readings %v)", got, readings[0], readings)
			}
		})
	}
}
