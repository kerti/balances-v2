package repo_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// TestNameLists_OrderCaseInsensitivelyThenByID pins the one ordering every
// user-visible name list shares (ADR-0060 R5): ASCII-case-insensitive, equal
// names broken by id, and a name that starts with a non-ASCII letter after
// every ASCII one. On Postgres the queries spell it
// `ORDER BY lower(name) COLLATE "C", id`; slice 6 re-spells it
// `COLLATE NOCASE, id` and this test must pass unchanged, so it holds no two
// names that differ only by the case of a non-ASCII letter (Postgres' lower()
// folds those together, SQLite's NOCASE does not).
//
// Rows are inserted in reverse id order, so neither insertion order nor
// created_at can stand in for the id tie-break, and the lower-case twin gets
// the lower id, so a case-sensitive sort ("Apple" < "apple") cannot pass.
//
// covers: INV-PRESENTATION-40
func TestNameLists_OrderCaseInsensitivelyThenByID(t *testing.T) {
	// (n, name): ids are n; apple/Apple are the tie pair.
	names := []string{"apple", "Apple", "zed", "Émile", "banana", "Cherry"}
	want := []string{"apple", "Apple", "banana", "Cherry", "zed", "Émile"}
	month := time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		// tieFree drops the "Apple" twin: the list cannot hold two names that
		// differ only by case (tags are unique on lower(name)).
		tieFree bool
		// seed inserts one row per name into hid with id(i), in the given order.
		seed func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(i int) uuid.UUID, i int, name string)
		list func(t *testing.T, q *db.Queries, hid uuid.UUID) []string
	}{
		{
			name: "ListEligibleAssetsForMonth",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateAsset(context.Background(), db.CreateAssetParams{
						HouseholdID: hid, DisplayName: name, Subtype: "bank_account", OwnershipType: "joint",
						NativeCurrency: "IDR", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListEligibleAssetsForMonth(context.Background(), db.ListEligibleAssetsForMonthParams{HouseholdID: hid, YearMonth: dbtime.NewDatePtr(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListEligibleAssetsForMonthRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListTaggableItemsByHousehold",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateAsset(context.Background(), db.CreateAssetParams{
						HouseholdID: hid, DisplayName: name, Subtype: "bank_account", OwnershipType: "joint",
						NativeCurrency: "IDR", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListTaggableItemsByHousehold(context.Background(), db.ListTaggableItemsByHouseholdParams{HouseholdID: hid, MonthStart: dbtime.NewDate(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListTaggableItemsByHouseholdRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListEligibleLiabilitiesForMonth",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateLiability(context.Background(), db.CreateLiabilityParams{
						HouseholdID: hid, DisplayName: name, Subtype: "personal", OwnershipType: "joint",
						NativeCurrency: "IDR", CounterpartyName: "x", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListEligibleLiabilitiesForMonth(context.Background(), db.ListEligibleLiabilitiesForMonthParams{HouseholdID: hid, YearMonth: dbtime.NewDatePtr(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListEligibleLiabilitiesForMonthRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListEligibleReceivablesForMonth",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateReceivable(context.Background(), db.CreateReceivableParams{
						HouseholdID: hid, DisplayName: name, OwnershipType: "joint",
						NativeCurrency: "IDR", CounterpartyName: "x", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListEligibleReceivablesForMonth(context.Background(), db.ListEligibleReceivablesForMonthParams{HouseholdID: hid, YearMonth: dbtime.NewDatePtr(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListEligibleReceivablesForMonthRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListEligibleQtyPriceInvestmentsForMonth",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateInvestment(context.Background(), db.CreateInvestmentParams{
						HouseholdID: hid, DisplayName: name, Subtype: "stock", OwnershipType: "joint",
						NativeCurrency: "IDR", RiskProfile: "medium", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListEligibleQtyPriceInvestmentsForMonth(context.Background(), db.ListEligibleQtyPriceInvestmentsForMonthParams{HouseholdID: hid, YearMonth: dbtime.NewDatePtr(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListEligibleQtyPriceInvestmentsForMonthRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListEligibleAccruedInvestmentsForMonth",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				ctx := context.Background()
				mustNoErr(t, func() error {
					_, err := q.CreateInvestment(ctx, db.CreateInvestmentParams{
						HouseholdID: hid, DisplayName: name, Subtype: "time_deposit", OwnershipType: "joint",
						NativeCurrency: "IDR", RiskProfile: "low", EntryType: repo.EntryTypeAcquired, NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
				mustNoErr(t, func() error {
					_, err := q.CreateTimeDepositDetails(ctx, db.CreateTimeDepositDetailsParams{
						InvestmentID: id(i), BankName: "b", Principal: scaled.N4(decimal.NewFromInt(1000)), InterestRate: scaled.N8(decimal.NewFromInt(5)),
						TermMonths: 12, PlacementDate: dbtime.NewDate(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)),
						MaturityDate: dbtime.NewDate(time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)), RolloverPolicy: "no_rollover",
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListEligibleAccruedInvestmentsForMonth(context.Background(), db.ListEligibleAccruedInvestmentsForMonthParams{HouseholdID: hid, YearMonth: dbtime.NewDatePtr(month)})
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.ListEligibleAccruedInvestmentsForMonthRow) string { return r.DisplayName })
			},
		},
		{
			name: "ListUsersByHousehold",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateUser(context.Background(), db.CreateUserParams{
						NewID: id(i), HouseholdID: hid, DisplayName: name, Email: fmt.Sprintf("g%d@example.com", i),
						GoogleSub: fmt.Sprintf("sub-g%d", i), Locale: "en-GB", TimeZone: "UTC", Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListUsersByHousehold(context.Background(), hid)
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.User) string { return r.DisplayName })
			},
		},
		{
			name: "ListDormantMembersByHousehold",
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateLocalUser(context.Background(), db.CreateLocalUserParams{
						NewID: id(i), HouseholdID: hid, DisplayName: name, Email: fmt.Sprintf("l%d@example.com", i),
						Locale: "en-GB", TimeZone: "UTC", Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListDormantMembersByHousehold(context.Background(), hid)
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.User) string { return r.DisplayName })
			},
		},
		{
			name:    "ListTagsByHousehold",
			tieFree: true,
			seed: func(t *testing.T, q *db.Queries, hid uuid.UUID, id func(int) uuid.UUID, i int, name string) {
				mustNoErr(t, func() error {
					_, err := q.CreateTag(context.Background(), db.CreateTagParams{
						HouseholdID: hid, Name: name, Color: "#336699", NewID: id(i), Now: testutil.Now(),
					})
					return err
				})
			},
			list: func(t *testing.T, q *db.Queries, hid uuid.UUID) []string {
				rows, err := q.ListTagsByHousehold(context.Background(), hid)
				mustNoErr(t, func() error { return err })
				return mapNames(rows, func(r db.Tag) string { return r.Name })
			},
		},
	}

	for ci, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tdb := testutil.NewTestDB(t)
			q := db.New(tdb.Pool)
			ctx := context.Background()

			// A household of its own, so the dormant-member and user lists hold
			// only the seeded rows.
			h, err := q.CreateHousehold(ctx, db.CreateHouseholdParams{
				DisplayName: "Order", ReportingCurrency: "IDR", NewID: uuid.New(), Now: testutil.Now(),
			})
			mustNoErr(t, func() error { return err })

			id := func(i int) uuid.UUID {
				return uuid.MustParse(fmt.Sprintf("00000000-0000-0000-%04d-%012d", ci+1, i))
			}
			wantHere := want
			if c.tieFree {
				wantHere = slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == "Apple" })
			}
			for i := len(names) - 1; i >= 0; i-- {
				if c.tieFree && names[i] == "Apple" {
					continue
				}
				c.seed(t, q, h.ID, id, i+1, names[i])
			}

			got := c.list(t, q, h.ID)
			if !slices.Equal(got, wantHere) {
				t.Errorf("%s order = %q, want %q", c.name, got, wantHere)
			}
		})
	}
}

func mustNoErr(t *testing.T, f func() error) {
	t.Helper()
	if err := f(); err != nil {
		t.Fatal(err)
	}
}

func mapNames[T any](rows []T, name func(T) string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = name(r)
	}
	return out
}
