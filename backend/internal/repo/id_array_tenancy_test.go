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
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// TestIDArrayQueries_HouseholdFilterInSQL pins the belt-and-suspenders rule for
// every query that takes an array of position ids (ADR-0060 R5, conventions.md):
// the household is filtered in SQL, not only trusted from the caller that built
// the list. Each query is called twice with the same ids — Alice's own — once
// under Alice's household (the happy path: exactly the rows she owns) and once
// under Bob's, which must return nothing. Drop a household filter from any of
// the 22 queries and its second call returns Alice's rows.
//
// covers: INV-TENANCY-14
// covers: INV-TENANCY-01
// covers: INV-TENANCY-04
// covers: INV-TENANCY-05
// covers: INV-TENANCY-06
// covers: INV-TENANCY-07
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
		for _, m := range []time.Time{april, may} {
			_, err := assets.CreateAssetSnapshot(ctx, repo.CreateAssetSnapshotParams{
				AssetID: id, YearMonth: m, Amount: decimal.NewFromInt(1000), Currency: "IDR",
			})
			must(err)
		}
	}

	liabilities := repo.NewLiabilityRepo(tdb.Pool)
	liability, err := liabilities.CreateLiability(ctx, repo.CreateLiabilityParams{
		DisplayName: "KPR", Subtype: "institutional", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Bank",
	})
	must(err)
	for _, m := range []time.Time{april, may} {
		_, err := liabilities.CreateLiabilitySnapshot(ctx, repo.CreateLiabilitySnapshotParams{
			LiabilityID: liability.ID, YearMonth: m, Amount: decimal.NewFromInt(500), Currency: "IDR",
		})
		must(err)
	}

	receivables := repo.NewReceivableRepo(tdb.Pool)
	receivable, err := receivables.CreateReceivable(ctx, repo.CreateReceivableParams{
		DisplayName: "Loan", OwnershipType: "joint", NativeCurrency: "IDR", CounterpartyName: "Brother",
	})
	must(err)
	for _, m := range []time.Time{april, may} {
		_, err := receivables.CreateReceivableSnapshot(ctx, repo.CreateReceivableSnapshotParams{
			ReceivableID: receivable.ID, YearMonth: m, Amount: decimal.NewFromInt(300), Currency: "IDR",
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
	for _, m := range []time.Time{april, may} {
		_, err := inv.CreateInvestmentSnapshot(ctx, repo.CreateInvestmentSnapshotParams{
			InvestmentID: stock.Investment.ID, YearMonth: m, Amount: decimal.NewFromInt(950_000), Currency: "IDR",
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
			r, err := q.ListLatestSnapshotsByAssetIDsAsOfMonth(ctx, db.ListLatestSnapshotsByAssetIDsAsOfMonthParams{HouseholdID: h, AssetIds: assetIDs, YearMonth: may})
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
			r, err := q.ListLatestSnapshotsByLiabilityIDsAsOfMonth(ctx, db.ListLatestSnapshotsByLiabilityIDsAsOfMonthParams{HouseholdID: h, LiabilityIds: []uuid.UUID{liability.ID}, YearMonth: may})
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
			r, err := q.ListLatestSnapshotsByReceivableIDsAsOfMonth(ctx, db.ListLatestSnapshotsByReceivableIDsAsOfMonthParams{HouseholdID: h, ReceivableIds: []uuid.UUID{receivable.ID}, YearMonth: may})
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
			r, err := q.ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonth(ctx, db.ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonthParams{HouseholdID: h, InvestmentIds: invIDs, YearMonth: may})
			return len(r), err
		}},
		{"ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth", 2, func(h uuid.UUID) (int, error) {
			r, err := q.ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth(ctx, db.ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonthParams{HouseholdID: h, InvestmentIds: invIDs, YearMonth: may})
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
}
