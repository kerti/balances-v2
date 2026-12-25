package repo_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// The two Snapshot rules the database used to answer by constraint name are
// checked in Go before the write (ADR-0060 R5): the as-of date falls in the
// year_month's month, and a position has at most one live Snapshot per month.
// The constraints stay as the backstop, and a hit nobody expected is a 500.
// These tests drive every group (asset, liability, receivable, and both
// investment shapes) through the repo's create, and through the generated query
// directly for the backstop.

// precheckGroup adapts one snapshot group's create onto the shared scenarios.
type precheckGroup struct {
	replaceGroup
	// create goes through the repo, the way a handler does.
	createAt func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error
	// raw calls the generated insert directly, skipping every Go check.
	raw func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error
}

func precheckGroups(pool *sql.DB) []precheckGroup {
	ar := repo.NewAssetRepo(pool)
	lr := repo.NewLiabilityRepo(pool)
	rr := repo.NewReceivableRepo(pool)
	ir := repo.NewInvestmentRepo(pool)
	base := replaceGroups(pool)
	one := decimal.NewFromInt(1)
	return []precheckGroup{
		{
			replaceGroup: base[0],
			createAt: func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := ar.CreateAssetSnapshot(ctx, repo.CreateAssetSnapshotParams{AssetID: pos, YearMonth: month, Amount: one, Currency: "IDR", AsOfDate: asOf})
				return err
			},
			raw: func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := q.CreateAssetSnapshot(ctx, db.CreateAssetSnapshotParams{
					ID: pos, YearMonth: dbtime.NewDate(month), Amount: scaled.N4(one), Currency: "IDR", AsOfDate: dbtime.DatePtr(asOf),
					HouseholdID: hid, NewID: uuid.New(), Now: testutil.Now(),
				})
				return err
			},
		},
		{
			replaceGroup: base[1],
			createAt: func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := lr.CreateLiabilitySnapshot(ctx, repo.CreateLiabilitySnapshotParams{LiabilityID: pos, YearMonth: month, Amount: one, Currency: "IDR", AsOfDate: asOf})
				return err
			},
			raw: func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := q.CreateLiabilitySnapshot(ctx, db.CreateLiabilitySnapshotParams{
					ID: pos, YearMonth: dbtime.NewDate(month), Amount: scaled.N4(one), Currency: "IDR", AsOfDate: dbtime.DatePtr(asOf),
					HouseholdID: hid, NewID: uuid.New(), Now: testutil.Now(),
				})
				return err
			},
		},
		{
			replaceGroup: base[2],
			createAt: func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := rr.CreateReceivableSnapshot(ctx, repo.CreateReceivableSnapshotParams{ReceivableID: pos, YearMonth: month, Amount: one, Currency: "IDR", AsOfDate: asOf})
				return err
			},
			raw: func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error {
				_, err := q.CreateReceivableSnapshot(ctx, db.CreateReceivableSnapshotParams{
					ID: pos, YearMonth: dbtime.NewDate(month), Amount: scaled.N4(one), Currency: "IDR", AsOfDate: dbtime.DatePtr(asOf),
					HouseholdID: hid, NewID: uuid.New(), Now: testutil.Now(),
				})
				return err
			},
		},
		{
			replaceGroup: base[3],
			createAt: func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error {
				q, p := one, one
				_, err := ir.CreateInvestmentSnapshot(ctx, repo.CreateInvestmentSnapshotParams{
					InvestmentID: pos, YearMonth: month, Amount: one, Currency: "IDR", Quantity: &q, PricePerUnit: &p, AsOfDate: asOf,
				})
				return err
			},
			raw: func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error {
				qty, p := one, one
				_, err := q.CreateInvestmentSnapshot(ctx, db.CreateInvestmentSnapshotParams{
					ID: pos, YearMonth: dbtime.NewDate(month), Amount: scaled.N4(one), Currency: "IDR", Quantity: scaled.N8Ptr(&qty), PricePerUnit: scaled.N4Ptr(&p), AsOfDate: dbtime.DatePtr(asOf),
					HouseholdID: hid, NewID: uuid.New(), Now: testutil.Now(),
				})
				return err
			},
		},
		{
			replaceGroup: base[4],
			createAt: func(ctx context.Context, pos uuid.UUID, month time.Time, asOf *time.Time) error {
				a := one
				_, err := ir.CreateInvestmentSnapshot(ctx, repo.CreateInvestmentSnapshotParams{
					InvestmentID: pos, YearMonth: month, Amount: one, Currency: "IDR", AccruedInterest: &a, AsOfDate: asOf,
				})
				return err
			},
			raw: func(ctx context.Context, q *db.Queries, pos, hid uuid.UUID, month time.Time, asOf *time.Time) error {
				a := one
				_, err := q.CreateInvestmentSnapshot(ctx, db.CreateInvestmentSnapshotParams{
					ID: pos, YearMonth: dbtime.NewDate(month), Amount: scaled.N4(one), Currency: "IDR", AccruedInterest: scaled.N4Ptr(&a), AsOfDate: dbtime.DatePtr(asOf),
					HouseholdID: hid, NewID: uuid.New(), Now: testutil.Now(),
				})
				return err
			},
		},
	}
}

func countSnapshotRows(t *testing.T, pool *sql.DB, table, fkCol string, pos uuid.UUID, liveOnly bool) int {
	t.Helper()
	stmt := "SELECT COUNT(*) FROM " + table + " WHERE " + fkCol + " = ?1"
	if liveOnly {
		stmt += " AND deleted_at IS NULL"
	}
	var n int
	if err := pool.QueryRowContext(context.Background(), stmt, pos).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

var preMay = time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)

// The as-of rule is decided in Go on a create: the first and last day of the
// month pass, a date a day either side of the month, a year off, and the same
// month a year earlier are refused, and a refusal writes nothing.
//
// covers: INV-SNAPSHOTS-01
func TestSnapshotCreate_AsOfDateInMonthIsCheckedInGo(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	user := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice")
	ctx := identity.WithUser(context.Background(), user)

	cases := []struct {
		name string
		asOf *time.Time
		ok   bool
	}{
		{"no date", nil, true},
		{"first of the month", dayOf(2026, time.May, 1), true},
		{"mid month", dayOf(2026, time.May, 15), true},
		{"last of the month", dayOf(2026, time.May, 31), true},
		{"the day before the month", dayOf(2026, time.April, 30), false},
		{"the first of the next month", dayOf(2026, time.June, 1), false},
		{"the same month a year earlier", dayOf(2025, time.May, 15), false},
		{"the same month a year later", dayOf(2027, time.May, 15), false},
	}
	for _, g := range precheckGroups(tdb.Pool) {
		t.Run(g.name, func(t *testing.T) {
			pos := g.newPosition(t, ctx)
			written := 0
			for _, tc := range cases {
				err := g.createAt(ctx, pos, preMay, tc.asOf)
				switch {
				case tc.ok && err != nil:
					t.Errorf("%s: %v", tc.name, err)
				case tc.ok:
					written++
					// Free the month for the next case.
					if _, err := tdb.Pool.ExecContext(ctx, "UPDATE "+g.table+" SET deleted_at = ?2 WHERE "+g.fkCol+" = ?1", pos, testutil.Now()); err != nil {
						t.Fatalf("free the month: %v", err)
					}
				case !errors.Is(err, repo.ErrSnapshotDateOutsideMonth):
					t.Errorf("%s: err = %v, want ErrSnapshotDateOutsideMonth", tc.name, err)
				}
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, false); n != written {
				t.Errorf("rows = %d, want %d (a refused date must write nothing)", n, written)
			}
		})
	}
}

// The one-per-month rule is a read inside the create's own transaction: a month
// with a live Snapshot is ErrSnapshotMonthExists, a soft-deleted one does not
// count, and a different month is free.
//
// covers: INV-SNAPSHOTS-02
func TestSnapshotCreate_OneLivePerMonthIsReadInTheTransaction(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	user := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice")
	ctx := identity.WithUser(context.Background(), user)

	for _, g := range precheckGroups(tdb.Pool) {
		t.Run(g.name, func(t *testing.T) {
			pos := g.newPosition(t, ctx)
			if err := g.createAt(ctx, pos, preMay, nil); err != nil {
				t.Fatalf("first create: %v", err)
			}
			if err := g.createAt(ctx, pos, preMay, nil); !errors.Is(err, repo.ErrSnapshotMonthExists) {
				t.Fatalf("second create: err = %v, want ErrSnapshotMonthExists", err)
			}
			if err := g.createAt(ctx, pos, preMay.AddDate(0, 1, 0), nil); err != nil {
				t.Fatalf("a different month is free: %v", err)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, true); n != 2 {
				t.Fatalf("live rows = %d, want 2 (May once, June once)", n)
			}

			// Soft-delete May: the slot is released.
			if _, err := tdb.Pool.ExecContext(ctx,
				"UPDATE "+g.table+" SET deleted_at = ?3 WHERE "+g.fkCol+" = ?1 AND year_month = ?2", pos, dbtime.NewDate(preMay), testutil.Now()); err != nil {
				t.Fatalf("soft delete May: %v", err)
			}
			if err := g.createAt(ctx, pos, preMay, nil); err != nil {
				t.Fatalf("re-create after a soft delete: %v", err)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, true); n != 2 {
				t.Fatalf("live rows = %d, want 2", n)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, false); n != 3 {
				t.Fatalf("rows = %d, want 3 (the archived May stays)", n)
			}
		})
	}
}

// Ownership is answered before either rule, so a foreign position is a 404
// whatever the date or the month say and neither rule can be used to find out
// that an id exists in another Household. Alice's own create is the happy path.
//
// covers: INV-SNAPSHOTS-21, INV-TENANCY-01
func TestSnapshotCreate_ForeignPositionIsNotFoundBeforeEitherRule(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	bob := testutil.CreateHouseholdWithUser(t, q, "Bob")
	aliceCtx := identity.WithUser(context.Background(), alice)
	bobCtx := identity.WithUser(context.Background(), bob)

	for _, g := range precheckGroups(tdb.Pool) {
		t.Run(g.name, func(t *testing.T) {
			pos := g.newPosition(t, aliceCtx)
			if err := g.createAt(aliceCtx, pos, preMay, nil); err != nil {
				t.Fatalf("alice's own create: %v", err)
			}

			for name, tc := range map[string]struct {
				month time.Time
				asOf  *time.Time
			}{
				"a month alice already filled":                 {preMay, nil},
				"an out-of-month date":                         {preMay.AddDate(0, 1, 0), dayOf(2026, time.January, 3)},
				"an out-of-month date on alice's filled month": {preMay, dayOf(2026, time.January, 3)},
				"a free month and no date":                     {preMay.AddDate(0, 2, 0), nil},
			} {
				if err := g.createAt(bobCtx, pos, tc.month, tc.asOf); !errors.Is(err, repo.ErrNotFound) {
					t.Errorf("bob, %s: err = %v, want ErrNotFound", name, err)
				}
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, false); n != 1 {
				t.Errorf("rows = %d, want only alice's one", n)
			}
		})
	}
}

// The constraints are still in the schema as the backstop: with every Go check
// skipped (the generated insert called directly), an out-of-month date is a
// check violation and a second live month a unique violation, each classified
// without reading a name or a message, and neither writes a row.
//
// covers: INV-INTEGRITY-07
func TestSnapshotConstraints_StayAsTheBackstop(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	user := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice")
	ctx := identity.WithUser(context.Background(), user)
	q := db.New(tdb.Pool)

	for _, g := range precheckGroups(tdb.Pool) {
		t.Run(g.name, func(t *testing.T) {
			pos := g.newPosition(t, ctx)

			err := g.raw(ctx, q, pos, user.HouseholdID, preMay, dayOf(2026, time.April, 30))
			if got := dberr.Classify(err); got != dberr.KindCheck {
				t.Errorf("out-of-month insert: %v classified %v, want check", err, got)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, false); n != 0 {
				t.Errorf("rows after the refused insert = %d, want 0", n)
			}

			if err := g.raw(ctx, q, pos, user.HouseholdID, preMay, nil); err != nil {
				t.Fatalf("first raw insert: %v", err)
			}
			err = g.raw(ctx, q, pos, user.HouseholdID, preMay, nil)
			if got := dberr.Classify(err); got != dberr.KindUnique {
				t.Errorf("second live month: %v classified %v, want unique", err, got)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, false); n != 1 {
				t.Errorf("rows after the refused insert = %d, want 1", n)
			}
		})
	}
}

// A second writer on the file waits for the first and then sees what it wrote.
// Postgres had a race here the pre-check could not see: another transaction
// inserted the same month uncommitted, this create read the month as free, and
// its insert then lost on the unique index (an unclassified 500, never a guessed
// 409). SQLite has no such window: every write transaction is BEGIN IMMEDIATE
// (ADR-0060 R4), so the create takes the write lock first and reads second. Here
// a second connection holds the lock with May inserted; the create blocks at its
// BEGIN, and once the holder commits it reads May as taken and answers the clean
// ErrSnapshotMonthExists, not a unique violation. This replaces slice 4's
// Postgres-only lost-race test (#1076).
//
// covers: INV-SNAPSHOTS-02, INV-INTEGRITY-07, INV-INTEGRITY-11
func TestSnapshotCreate_ASecondWriterWaitsForTheLockAndThenSeesTheMonth(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	user := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice")
	ctx := identity.WithUser(context.Background(), user)

	holderPool, err := dbconn.Open(tdb.Path)
	if err != nil {
		t.Fatalf("open the other writer's connection: %v", err)
	}
	defer func() { _ = holderPool.Close() }()

	for _, g := range precheckGroups(tdb.Pool) {
		t.Run(g.name, func(t *testing.T) {
			pos := g.newPosition(t, ctx)

			// The other writer: takes the write lock (BEGIN IMMEDIATE, the DSN's
			// _txlock), inserts May, and holds its transaction open.
			other, err := holderPool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = other.Rollback() }()
			if err := g.raw(ctx, db.New(other), pos, user.HouseholdID, preMay, nil); err != nil {
				t.Fatalf("the other writer's insert: %v", err)
			}

			// This writer: the repo create. It cannot begin while the lock is held.
			done := make(chan error, 1)
			go func() {
				cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				done <- g.createAt(cctx, pos, preMay, nil)
			}()
			select {
			case err := <-done:
				t.Fatalf("the create finished while another writer held the lock: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := other.Commit(); err != nil {
				t.Fatalf("the other writer's commit: %v", err)
			}

			err = <-done
			if !errors.Is(err, repo.ErrSnapshotMonthExists) {
				t.Errorf("the create after the other writer committed = %v, want ErrSnapshotMonthExists", err)
			}
			if got := dberr.Classify(err); got != dberr.KindOther {
				t.Errorf("the error classifies as %v: a clean refusal must not be a constraint violation", got)
			}
			if n := countSnapshotRows(t, tdb.Pool, g.table, g.fkCol, pos, true); n != 1 {
				t.Errorf("live rows = %d, want only the first writer's", n)
			}
		})
	}
}

// A writer that cannot get the lock inside the busy timeout is refused at its
// BEGIN, with nothing written: the shape of `reset-password` or `seed-e2e` run
// against a server that is mid-write (ADR-0060 R4).
//
// covers: INV-INTEGRITY-11
func TestSecondWriterIsRefusedAtBeginAfterTheBusyTimeout(t *testing.T) {
	tdb := testutil.NewTestDB(t)

	impatient, err := dbconn.OpenWith(tdb.Path, dbconn.Options{BusyTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = impatient.Close() }()

	holder, err := tdb.Pool.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("holder begin: %v", err)
	}
	defer func() { _ = holder.Rollback() }()

	start := time.Now()
	_, err = impatient.BeginTx(context.Background(), nil)
	if err == nil {
		t.Fatal("a second writer began while the first held the lock")
	}
	if !strings.Contains(err.Error(), "locked") && !strings.Contains(err.Error(), "busy") {
		t.Errorf("refusal = %v, want a database-is-locked error", err)
	}
	if waited := time.Since(start); waited < 80*time.Millisecond {
		t.Errorf("refused after %v, want it to wait the busy timeout first", waited)
	}
}
