package repo_test

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// TestIDArrayQueries_HouseholdFilterInSQL pins the belt-and-suspenders rule for
// every query that takes an array of position ids (ADR-0060 R5, conventions.md):
// the household is filtered in SQL, not only trusted from the caller that built
// the list. Each query is called twice with the same ids — Alice's own — once
// under Alice's household (the happy path: exactly the rows she owns) and once
// under Bob's, which must return nothing. Drop a household filter from any of
// the 22 queries and its second call returns Alice's rows. The ListLatest*
// list-view reads also pin that the later month wins (the two months carry
// different amounts), and one query per table family is called with Alice's ids
// plus one of Bob's under Alice's household: only Alice's rows come back.
//
// covers: INV-TENANCY-14
func TestIDArrayQueries_HouseholdFilterInSQL(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)

	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	bob := testutil.CreateHouseholdWithUser(t, q, "Bob")
	ctx := identity.WithUser(context.Background(), alice)

	may := time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)
	april := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// ----- Alice's data: one of every position kind that has a batch read ---
	assets := repo.NewAssetRepo(tdb.Pool)
	bank, err := assets.CreateBankAccount(ctx, repo.CreateBankAccountParams{
		DisplayName: "BCA", OwnershipType: "joint", NativeCurrency: "IDR", BankName: "BCA", AccountNumber: "1", AccountType: "savings",
	})
	must(err)
	property, err := assets.CreateProperty(ctx, repo.CreatePropertyParams{
		DisplayName: "House", OwnershipType: "joint", NativeCurrency: "IDR", PropertyType: "house",
	})
	must(err)
	vehicle, err := assets.CreateVehicle(ctx, repo.CreateVehicleParams{
		DisplayName: "Car", OwnershipType: "joint", NativeCurrency: "IDR", VehicleType: "car",
	})
	must(err)
	assetIDs := []uuid.UUID{bank.Asset.ID, property.Asset.ID, vehicle.Asset.ID}
	for _, id := range assetIDs {
		for m, amt := range map[time.Time]int64{april: 1000, may: 1100} {
			_, err := assets.CreateAssetSnapshot(ctx, repo.CreateAssetSnapshotParams{
				AssetID: id, YearMonth: m, Amount: decimal.NewFromInt(amt), Currency: "IDR",
			})
			must(err)
		}
	}

	liabilities := repo.NewLiabilityRepo(tdb.Pool)
	liability, err := liabilities.CreateLiability(ctx, repo.CreateLiabilityParams{
		DisplayName: "KPR", Subtype: "institutional", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Bank",
	})
	must(err)
	for m, amt := range map[time.Time]int64{april: 500, may: 550} {
		_, err := liabilities.CreateLiabilitySnapshot(ctx, repo.CreateLiabilitySnapshotParams{
			LiabilityID: liability.ID, YearMonth: m, Amount: decimal.NewFromInt(amt), Currency: "IDR",
		})
		must(err)
	}

	receivables := repo.NewReceivableRepo(tdb.Pool)
	receivable, err := receivables.CreateReceivable(ctx, repo.CreateReceivableParams{
		DisplayName: "Loan", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Brother",
	})
	must(err)
	for m, amt := range map[time.Time]int64{april: 300, may: 330} {
		_, err := receivables.CreateReceivableSnapshot(ctx, repo.CreateReceivableSnapshotParams{
			ReceivableID: receivable.ID, YearMonth: m, Amount: decimal.NewFromInt(amt), Currency: "IDR",
		})
		must(err)
	}

	inv := repo.NewInvestmentRepo(tdb.Pool)
	stock, err := inv.CreateStock(ctx, repo.CreateStockParams{
		DisplayName: "BBCA", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", Ticker: "BBCA", Exchange: "IDX",
	})
	must(err)
	fund, err := inv.CreateMutualFund(ctx, repo.CreateMutualFundParams{
		DisplayName: "Fund", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", FundCode: "F1", FundType: "money_market",
	})
	must(err)
	purity, _ := decimal.NewFromString("0.9999")
	gold, err := inv.CreateGold(ctx, repo.CreateGoldParams{
		DisplayName: "Bar", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", Form: "bar", Purity: purity,
	})
	must(err)
	coupon, _ := decimal.NewFromString("0.0625")
	bond, err := inv.CreateBond(ctx, repo.CreateBondParams{
		DisplayName: "ORI", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", BondType: "govt_primary",
		Issuer: "RI", FaceValue: decPtr(decimal.NewFromInt(10_000_000)), CouponRate: coupon, CouponFrequency: "monthly",
		MaturityDate: time.Date(2029, time.October, 15, 0, 0, 0, 0, time.UTC),
	})
	must(err)
	rate, _ := decimal.NewFromString("0.055")
	td, err := inv.CreateTimeDeposit(ctx, repo.CreateTimeDepositParams{
		DisplayName: "TD", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", BankName: "BCA",
		Principal: decimal.NewFromInt(50_000_000), InterestRate: rate, TermMonths: 12,
		PlacementDate: time.Date(2026, time.January, 15, 0, 0, 0, 0, time.UTC),
		MaturityDate:  time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC), RolloverPolicy: "auto_renew_principal",
	})
	must(err)
	invIDs := []uuid.UUID{stock.Investment.ID, fund.Investment.ID, gold.Investment.ID, bond.Investment.ID, td.Investment.ID}

	qty, price := decimal.NewFromInt(100), decimal.NewFromInt(9500)
	for m, p := range map[time.Time]int64{april: 9500, may: 10_000} {
		price := decimal.NewFromInt(p)
		_, err := inv.CreateInvestmentSnapshot(ctx, repo.CreateInvestmentSnapshotParams{
			InvestmentID: stock.Investment.ID, YearMonth: m, Amount: qty.Mul(price), Currency: "IDR",
			Quantity: &qty, PricePerUnit: &price,
		})
		must(err)
	}
	accrued := decimal.NewFromInt(10)
	_, err = inv.CreateInvestmentSnapshot(ctx, repo.CreateInvestmentSnapshotParams{
		InvestmentID: td.Investment.ID, YearMonth: may, Amount: decimal.NewFromInt(50_000_010), Currency: "IDR",
		AccruedInterest: &accrued,
	})
	must(err)
	total := decimal.NewFromInt(950_000)
	_, err = inv.CreateInvestmentTransaction(ctx, repo.CreateInvestmentTransactionParams{
		InvestmentID: stock.Investment.ID, TransactionType: repo.TxnTypeBuy,
		TransactionDate: time.Date(2026, time.April, 4, 0, 0, 0, 0, time.UTC), Currency: "IDR",
		Amount: &total, Quantity: &qty, PricePerUnit: &price,
	})
	must(err)

	// ----- the 22 queries ---------------------------------------------------
	cases := []struct {
		name string
		want int // rows Alice's household gets for Alice's ids
		call func(hid uuid.UUID) (int, error)
	}{
		{"ListLatestSnapshotsByAssetIDs", 3, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestSnapshotsByAssetIDs(ctx, db.ListLatestSnapshotsByAssetIDsParams{HouseholdID: h, AssetIds: assetIDs})
			return len(r), err
		}},
		{"ListAssetSnapshotsByAssetIDs", 6, func(h uuid.UUID) (int, error) {
			r, err := q.ListAssetSnapshotsByAssetIDs(ctx, db.ListAssetSnapshotsByAssetIDsParams{HouseholdID: h, AssetIds: assetIDs})
			return len(r), err
		}},
		{"ListLatestSnapshotsByAssetIDsAsOfMonth", 3, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestSnapshotsByAssetIDsAsOfMonth(ctx, db.ListLatestSnapshotsByAssetIDsAsOfMonthParams{HouseholdID: h, AssetIds: assetIDs, YearMonth: dbtime.NewDate(may)})
			return len(r), err
		}},
		{"ListBankAccountDetailsByAssetIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListBankAccountDetailsByAssetIDs(ctx, db.ListBankAccountDetailsByAssetIDsParams{HouseholdID: h, AssetIds: assetIDs})
			return len(r), err
		}},
		{"ListPropertyDetailsByAssetIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListPropertyDetailsByAssetIDs(ctx, db.ListPropertyDetailsByAssetIDsParams{HouseholdID: h, AssetIds: assetIDs})
			return len(r), err
		}},
		{"ListVehicleDetailsByAssetIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListVehicleDetailsByAssetIDs(ctx, db.ListVehicleDetailsByAssetIDsParams{HouseholdID: h, AssetIds: assetIDs})
			return len(r), err
		}},
		{"ListLatestLiabilitySnapshotsByLiabilityIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestLiabilitySnapshotsByLiabilityIDs(ctx, db.ListLatestLiabilitySnapshotsByLiabilityIDsParams{HouseholdID: h, LiabilityIds: []uuid.UUID{liability.ID}})
			return len(r), err
		}},
		{"ListLiabilitySnapshotsByLiabilityIDs", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListLiabilitySnapshotsByLiabilityIDs(ctx, db.ListLiabilitySnapshotsByLiabilityIDsParams{HouseholdID: h, LiabilityIds: []uuid.UUID{liability.ID}})
			return len(r), err
		}},
		{"ListLatestSnapshotsByLiabilityIDsAsOfMonth", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestSnapshotsByLiabilityIDsAsOfMonth(ctx, db.ListLatestSnapshotsByLiabilityIDsAsOfMonthParams{HouseholdID: h, LiabilityIds: []uuid.UUID{liability.ID}, YearMonth: dbtime.NewDate(may)})
			return len(r), err
		}},
		{"ListLatestReceivableSnapshotsByReceivableIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestReceivableSnapshotsByReceivableIDs(ctx, db.ListLatestReceivableSnapshotsByReceivableIDsParams{HouseholdID: h, ReceivableIds: []uuid.UUID{receivable.ID}})
			return len(r), err
		}},
		{"ListReceivableSnapshotsByReceivableIDs", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListReceivableSnapshotsByReceivableIDs(ctx, db.ListReceivableSnapshotsByReceivableIDsParams{HouseholdID: h, ReceivableIds: []uuid.UUID{receivable.ID}})
			return len(r), err
		}},
		{"ListLatestSnapshotsByReceivableIDsAsOfMonth", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestSnapshotsByReceivableIDsAsOfMonth(ctx, db.ListLatestSnapshotsByReceivableIDsAsOfMonthParams{HouseholdID: h, ReceivableIds: []uuid.UUID{receivable.ID}, YearMonth: dbtime.NewDate(may)})
			return len(r), err
		}},
		{"ListLatestInvestmentSnapshotsByInvestmentIDs", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestInvestmentSnapshotsByInvestmentIDs(ctx, db.ListLatestInvestmentSnapshotsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListInvestmentSnapshotsByInvestmentIDs", 3, func(h uuid.UUID) (int, error) {
			r, err := q.ListInvestmentSnapshotsByInvestmentIDs(ctx, db.ListInvestmentSnapshotsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonth", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonth(ctx, db.ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonthParams{HouseholdID: h, InvestmentIds: invIDs, YearMonth: dbtime.NewDate(may)})
			return len(r), err
		}},
		{"ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth(ctx, db.ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonthParams{HouseholdID: h, InvestmentIds: invIDs, YearMonth: dbtime.NewDate(may)})
			return len(r), err
		}},
		{"ListInvestmentTransactionsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListInvestmentTransactionsByInvestmentIDs(ctx, db.ListInvestmentTransactionsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListStockDetailsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListStockDetailsByInvestmentIDs(ctx, db.ListStockDetailsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListMutualFundDetailsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListMutualFundDetailsByInvestmentIDs(ctx, db.ListMutualFundDetailsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListGoldDetailsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListGoldDetailsByInvestmentIDs(ctx, db.ListGoldDetailsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListBondDetailsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListBondDetailsByInvestmentIDs(ctx, db.ListBondDetailsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
		{"ListTimeDepositDetailsByInvestmentIDs", 1, func(h uuid.UUID) (int, error) {
			r, err := q.ListTimeDepositDetailsByInvestmentIDs(ctx, db.ListTimeDepositDetailsByInvestmentIDsParams{HouseholdID: h, InvestmentIds: invIDs})
			return len(r), err
		}},
	}
	if len(cases) != 22 {
		t.Fatalf("expected the 22 id-array queries that gained a household filter, have %d", len(cases))
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.call(alice.HouseholdID)
			if err != nil {
				t.Fatalf("alice's household: %v", err)
			}
			if got != c.want {
				t.Errorf("alice's household, alice's ids: %d rows, want %d", got, c.want)
			}
			foreign, err := c.call(bob.HouseholdID)
			if err != nil {
				t.Fatalf("bob's household: %v", err)
			}
			if foreign != 0 {
				t.Errorf("bob's household, alice's ids: %d rows, want 0", foreign)
			}
		})
	}

	// ----- the later month wins on the ListLatest* list-view reads ----------
	t.Run("ListLatest* returns the later month's amount", func(t *testing.T) {
		amountOf := func(t *testing.T, got []decimal.Decimal, want ...int64) {
			t.Helper()
			if len(got) != len(want) {
				t.Fatalf("%d rows, want %d", len(got), len(want))
			}
			sort.Slice(got, func(i, j int) bool { return got[i].LessThan(got[j]) })
			for i, w := range want {
				if !got[i].Equal(decimal.NewFromInt(w)) {
					t.Errorf("amounts = %v, want %v (the later month, not the earlier)", got, want)
					return
				}
			}
		}
		t.Run("assets", func(t *testing.T) {
			r, err := q.ListLatestSnapshotsByAssetIDs(ctx, db.ListLatestSnapshotsByAssetIDsParams{HouseholdID: alice.HouseholdID, AssetIds: assetIDs})
			must(err)
			var got []decimal.Decimal
			for _, s := range r {
				got = append(got, s.Amount.Decimal)
			}
			amountOf(t, got, 1100, 1100, 1100)
		})
		t.Run("liabilities", func(t *testing.T) {
			r, err := q.ListLatestLiabilitySnapshotsByLiabilityIDs(ctx, db.ListLatestLiabilitySnapshotsByLiabilityIDsParams{HouseholdID: alice.HouseholdID, LiabilityIds: []uuid.UUID{liability.ID}})
			must(err)
			var got []decimal.Decimal
			for _, s := range r {
				got = append(got, s.Amount.Decimal)
			}
			amountOf(t, got, 550)
		})
		t.Run("receivables", func(t *testing.T) {
			r, err := q.ListLatestReceivableSnapshotsByReceivableIDs(ctx, db.ListLatestReceivableSnapshotsByReceivableIDsParams{HouseholdID: alice.HouseholdID, ReceivableIds: []uuid.UUID{receivable.ID}})
			must(err)
			var got []decimal.Decimal
			for _, s := range r {
				got = append(got, s.Amount.Decimal)
			}
			amountOf(t, got, 330)
		})
		t.Run("investments", func(t *testing.T) {
			r, err := q.ListLatestInvestmentSnapshotsByInvestmentIDs(ctx, db.ListLatestInvestmentSnapshotsByInvestmentIDsParams{HouseholdID: alice.HouseholdID, InvestmentIds: invIDs})
			must(err)
			var got []decimal.Decimal
			for _, s := range r {
				got = append(got, s.Amount.Decimal)
			}
			amountOf(t, got, 1_000_000, 50_000_010)
		})
	})

	// ----- a mixed array: Alice's ids plus one of Bob's ---------------------
	t.Run("mixed ids return only the household's own rows", func(t *testing.T) {
		bobCtx := identity.WithUser(context.Background(), bob)
		bobAsset, err := assets.CreateVehicle(bobCtx, repo.CreateVehicleParams{
			DisplayName: "Bob car", OwnershipType: "joint", NativeCurrency: "IDR", VehicleType: "car",
		})
		must(err)
		_, err = assets.CreateAssetSnapshot(bobCtx, repo.CreateAssetSnapshotParams{AssetID: bobAsset.Asset.ID, YearMonth: may, Amount: decimal.NewFromInt(7777), Currency: "IDR"})
		must(err)
		bobLiab, err := liabilities.CreateLiability(bobCtx, repo.CreateLiabilityParams{
			DisplayName: "Bob loan", Subtype: "personal", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Pal",
		})
		must(err)
		_, err = liabilities.CreateLiabilitySnapshot(bobCtx, repo.CreateLiabilitySnapshotParams{LiabilityID: bobLiab.ID, YearMonth: may, Amount: decimal.NewFromInt(7777), Currency: "IDR"})
		must(err)
		bobRecv, err := receivables.CreateReceivable(bobCtx, repo.CreateReceivableParams{
			DisplayName: "Bob owed", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Pal",
		})
		must(err)
		_, err = receivables.CreateReceivableSnapshot(bobCtx, repo.CreateReceivableSnapshotParams{ReceivableID: bobRecv.ID, YearMonth: may, Amount: decimal.NewFromInt(7777), Currency: "IDR"})
		must(err)
		bobStock, err := inv.CreateStock(bobCtx, repo.CreateStockParams{
			DisplayName: "Bob shares", OwnershipType: "joint", NativeCurrency: "IDR", RiskProfile: "medium", Ticker: "ZZZZ", Exchange: "IDX",
		})
		must(err)
		bq, bp := decimal.NewFromInt(1), decimal.NewFromInt(7777)
		_, err = inv.CreateInvestmentSnapshot(bobCtx, repo.CreateInvestmentSnapshotParams{
			InvestmentID: bobStock.Investment.ID, YearMonth: may, Amount: decimal.NewFromInt(7777), Currency: "IDR", Quantity: &bq, PricePerUnit: &bp,
		})
		must(err)

		mixedAssets := append(append([]uuid.UUID{}, assetIDs...), bobAsset.Asset.ID)
		a, err := q.ListLatestSnapshotsByAssetIDs(ctx, db.ListLatestSnapshotsByAssetIDsParams{HouseholdID: alice.HouseholdID, AssetIds: mixedAssets})
		must(err)
		if len(a) != 3 {
			t.Errorf("assets: %d rows for alice's 3 ids + bob's 1, want 3", len(a))
		}
		for _, s := range a {
			if s.AssetID == bobAsset.Asset.ID {
				t.Error("assets: bob's snapshot returned under alice's household")
			}
		}
		l, err := q.ListLatestLiabilitySnapshotsByLiabilityIDs(ctx, db.ListLatestLiabilitySnapshotsByLiabilityIDsParams{HouseholdID: alice.HouseholdID, LiabilityIds: []uuid.UUID{liability.ID, bobLiab.ID}})
		must(err)
		if len(l) != 1 || l[0].LiabilityID != liability.ID {
			t.Errorf("liabilities: %+v, want only alice's", l)
		}
		r, err := q.ListLatestReceivableSnapshotsByReceivableIDs(ctx, db.ListLatestReceivableSnapshotsByReceivableIDsParams{HouseholdID: alice.HouseholdID, ReceivableIds: []uuid.UUID{receivable.ID, bobRecv.ID}})
		must(err)
		if len(r) != 1 || r[0].ReceivableID != receivable.ID {
			t.Errorf("receivables: %+v, want only alice's", r)
		}
		mixedInv := append(append([]uuid.UUID{}, invIDs...), bobStock.Investment.ID)
		iv, err := q.ListLatestInvestmentSnapshotsByInvestmentIDs(ctx, db.ListLatestInvestmentSnapshotsByInvestmentIDsParams{HouseholdID: alice.HouseholdID, InvestmentIds: mixedInv})
		must(err)
		if len(iv) != 2 {
			t.Errorf("investments: %d rows for alice's ids + bob's 1, want 2", len(iv))
		}
		for _, s := range iv {
			if s.InvestmentID == bobStock.Investment.ID {
				t.Error("investments: bob's snapshot returned under alice's household")
			}
		}
	})
}
