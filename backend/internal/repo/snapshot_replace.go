package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

// Replacing a Snapshot archives, never overwrites (ADR-0058 §1). Every write
// that changes the values of a position's snapshot for a month (Edit, bulk
// entry, import) soft-deletes the live row and inserts the new values inside
// the caller's transaction, so the earlier value survives as an ordinary
// soft-deleted row. `supersedes` stays NULL: it keeps its one meaning, "a close
// row displaced this" (ADR-0052 §2), because a compacted backup carries every
// archived row a live row supersedes. The one exception is a close row replaced
// by another 0-value reading, which inherits the link (carriedSupersedes, #912).
//
// A write whose fields all equal the live row's is unchanged and writes
// nothing, so re-saving or re-importing identical data creates no archived rows.
// The four groups are parallel implementations (the sqlc queries are per-table),
// like the rest of this package.

type replaceOutcome int

const (
	replaceInserted  replaceOutcome = iota // the month had no live row
	replaceReplaced                        // a live row was archived and the new values inserted
	replaceUnchanged                       // identical to the live row, nothing written
)

// BulkResult is the tally of a bulk save: Written is the rows that created or
// replaced a snapshot, Replaced the subset that archived an earlier value,
// Unchanged the rows identical to the live snapshot and so skipped.
type BulkResult struct {
	Written   int
	Replaced  int
	Unchanged int
}

func (b *BulkResult) add(o replaceOutcome) {
	switch o {
	case replaceInserted:
		b.Written++
	case replaceReplaced:
		b.Written++
		b.Replaced++
	case replaceUnchanged:
		b.Unchanged++
	}
}

// AssetSnapshotWrite is the response to a single snapshot write that replaces
// the live row: the new snapshot plus the id of the row it displaced (nil when
// nothing was replaced), which the client needs to offer Undo.
type AssetSnapshotWrite struct {
	db.AssetSnapshot
	ReplacedID *uuid.UUID `json:"replaced_id"`
}

type LiabilitySnapshotWrite struct {
	db.LiabilitySnapshot
	ReplacedID *uuid.UUID `json:"replaced_id"`
}

type ReceivableSnapshotWrite struct {
	db.ReceivableSnapshot
	ReplacedID *uuid.UUID `json:"replaced_id"`
}

type InvestmentSnapshotWrite struct {
	db.InvestmentSnapshot
	ReplacedID *uuid.UUID `json:"replaced_id"`
}

// Column scales: quantity is 8 decimals; every other snapshot decimal is
// 4. The incoming value is rounded to its column's scale first,
// because the column holds only its own scale: a client-derived amount (quantity ×
// price carries up to 12 places) must not read as a change against its stored self.
const (
	amountScale   = 4
	quantityScale = 8
)

func sameDecimal(stored, incoming decimal.Decimal, scale int32) bool {
	return stored.Equal(incoming.Round(scale))
}

func sameOptDecimal(a, b *decimal.Decimal, scale int32) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameDecimal(*a, *b, scale)
}

// sameOptString compares notes. An absent note and an empty one both mean "no
// note": a workbook cell is blank either way, so one must not read as a change
// against the other.
func sameOptString(a, b *string) bool {
	return deref(a) == deref(b)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// sameOptDate compares calendar dates; as_of_date is a DATE column.
func sameOptDate(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// Decimals compare by value (1.5 == 1.5000), never by string: the column
// returns its stored scale, the request carries whatever the client typed.

func assetSnapshotUnchanged(cur db.AssetSnapshot, p db.CreateAssetSnapshotParams) bool {
	return sameDecimal(cur.Amount.Decimal, p.Amount.Decimal, amountScale) && cur.Currency == p.Currency &&
		sameOptDate(dbtime.TimePtr(cur.AsOfDate), dbtime.TimePtr(p.AsOfDate)) && sameOptString(cur.Description, p.Description)
}

func liabilitySnapshotUnchanged(cur db.LiabilitySnapshot, p db.CreateLiabilitySnapshotParams) bool {
	return sameDecimal(cur.Amount.Decimal, p.Amount.Decimal, amountScale) && cur.Currency == p.Currency &&
		sameOptDate(dbtime.TimePtr(cur.AsOfDate), dbtime.TimePtr(p.AsOfDate)) && sameOptString(cur.Description, p.Description)
}

func receivableSnapshotUnchanged(cur db.ReceivableSnapshot, p db.CreateReceivableSnapshotParams) bool {
	return sameDecimal(cur.Amount.Decimal, p.Amount.Decimal, amountScale) && cur.Currency == p.Currency &&
		sameOptDate(dbtime.TimePtr(cur.AsOfDate), dbtime.TimePtr(p.AsOfDate)) && sameOptString(cur.Description, p.Description)
}

func investmentSnapshotUnchanged(cur db.InvestmentSnapshot, p db.CreateInvestmentSnapshotParams) bool {
	return sameDecimal(cur.Amount.Decimal, p.Amount.Decimal, amountScale) && cur.Currency == p.Currency &&
		sameOptDecimal(cur.Quantity.Dec(), p.Quantity.Dec(), quantityScale) &&
		sameOptDecimal(cur.PricePerUnit.Dec(), p.PricePerUnit.Dec(), amountScale) &&
		sameOptDecimal(cur.AccruedInterest.Dec(), p.AccruedInterest.Dec(), amountScale) &&
		sameOptDate(dbtime.TimePtr(cur.AsOfDate), dbtime.TimePtr(p.AsOfDate)) && sameOptString(cur.Description, p.Description)
}

// mapSnapshotWriteErr folds a Snapshot insert's error into the repo's
// vocabulary. A constraint violation is not mapped: the as-of and one-per-month
// rules are checked before the write (snapshot_check.go), so one that still
// fires is a bug or a race and stays a wrapped, unclassified 500 (ADR-0060 R5).
func mapSnapshotWriteErr(op string, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return fmt.Errorf("%s: %w", op, err)
}

// carriedSupersedes is the `supersedes` a replacement row inherits from the live
// row it archives. A close row names the snapshot its terminal flip displaced
// (ADR-0052 §2); when a write replaces that close row with another 0-value
// reading (an import carrying a different statement date, #912) the link moves to
// the replacement, so un-terminate still hands the displaced snapshot back
// (INV-LIFECYCLE-04). A non-zero replacement is the user's own value: it wins
// over the archive on un-terminate, so it stays an ordinary row naming nothing.
func carriedSupersedes(cur *uuid.UUID, amount decimal.Decimal) *uuid.UUID {
	if cur == nil || !amount.Round(amountScale).IsZero() {
		return nil
	}
	return cur
}

// replaceAssetSnapshot writes p as the live asset snapshot for p.YearMonth
// inside qtx's transaction. It returns the live row after the write and, when
// an earlier live row was archived, that row's id. Create's ownership CTE is
// the tenancy gate for the insert; the read and the archive carry the
// household filter themselves.
func replaceAssetSnapshot(ctx context.Context, qtx *db.Queries, user uuid.UUID, p db.CreateAssetSnapshotParams) (db.AssetSnapshot, *uuid.UUID, replaceOutcome, error) {
	var replacedID *uuid.UUID
	cur, err := qtx.GetAssetSnapshotAtMonth(ctx, db.GetAssetSnapshotAtMonthParams{
		AssetID: p.ID, YearMonth: p.YearMonth, HouseholdID: p.HouseholdID,
	})
	switch {
	case err == nil:
		if assetSnapshotUnchanged(cur, p) {
			return cur, nil, replaceUnchanged, nil
		}
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.AssetSnapshot{}, nil, 0, err
		}
		p.Supersedes = carriedSupersedes(cur.Supersedes, p.Amount.Decimal)
		rows, err := qtx.SoftDeleteAssetSnapshot(ctx, db.SoftDeleteAssetSnapshotParams{
			ID: cur.ID, HouseholdID: p.HouseholdID, UpdatedBy: &user, Now: p.Now,
		})
		if err != nil {
			return db.AssetSnapshot{}, nil, 0, fmt.Errorf("archive asset snapshot: %w", err)
		}
		if rows == 0 {
			return db.AssetSnapshot{}, nil, 0, ErrNotFound
		}
		id := cur.ID
		replacedID = &id
	case errors.Is(err, sql.ErrNoRows):
		// No live row: a plain insert.
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.AssetSnapshot{}, nil, 0, err
		}
	default:
		return db.AssetSnapshot{}, nil, 0, fmt.Errorf("get asset snapshot at month: %w", err)
	}
	snap, err := qtx.CreateAssetSnapshot(ctx, p)
	if err != nil {
		return db.AssetSnapshot{}, nil, 0, mapSnapshotWriteErr("create asset snapshot", err)
	}
	if replacedID != nil {
		return snap, replacedID, replaceReplaced, nil
	}
	return snap, nil, replaceInserted, nil
}

func replaceLiabilitySnapshot(ctx context.Context, qtx *db.Queries, user uuid.UUID, p db.CreateLiabilitySnapshotParams) (db.LiabilitySnapshot, *uuid.UUID, replaceOutcome, error) {
	var replacedID *uuid.UUID
	cur, err := qtx.GetLiabilitySnapshotAtMonth(ctx, db.GetLiabilitySnapshotAtMonthParams{
		LiabilityID: p.ID, YearMonth: p.YearMonth, HouseholdID: p.HouseholdID,
	})
	switch {
	case err == nil:
		if liabilitySnapshotUnchanged(cur, p) {
			return cur, nil, replaceUnchanged, nil
		}
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.LiabilitySnapshot{}, nil, 0, err
		}
		p.Supersedes = carriedSupersedes(cur.Supersedes, p.Amount.Decimal)
		rows, err := qtx.SoftDeleteLiabilitySnapshot(ctx, db.SoftDeleteLiabilitySnapshotParams{
			ID: cur.ID, HouseholdID: p.HouseholdID, UpdatedBy: &user, Now: p.Now,
		})
		if err != nil {
			return db.LiabilitySnapshot{}, nil, 0, fmt.Errorf("archive liability snapshot: %w", err)
		}
		if rows == 0 {
			return db.LiabilitySnapshot{}, nil, 0, ErrNotFound
		}
		id := cur.ID
		replacedID = &id
	case errors.Is(err, sql.ErrNoRows):
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.LiabilitySnapshot{}, nil, 0, err
		}
	default:
		return db.LiabilitySnapshot{}, nil, 0, fmt.Errorf("get liability snapshot at month: %w", err)
	}
	snap, err := qtx.CreateLiabilitySnapshot(ctx, p)
	if err != nil {
		return db.LiabilitySnapshot{}, nil, 0, mapSnapshotWriteErr("create liability snapshot", err)
	}
	if replacedID != nil {
		return snap, replacedID, replaceReplaced, nil
	}
	return snap, nil, replaceInserted, nil
}

func replaceReceivableSnapshot(ctx context.Context, qtx *db.Queries, user uuid.UUID, p db.CreateReceivableSnapshotParams) (db.ReceivableSnapshot, *uuid.UUID, replaceOutcome, error) {
	var replacedID *uuid.UUID
	cur, err := qtx.GetReceivableSnapshotAtMonth(ctx, db.GetReceivableSnapshotAtMonthParams{
		ReceivableID: p.ID, YearMonth: p.YearMonth, HouseholdID: p.HouseholdID,
	})
	switch {
	case err == nil:
		if receivableSnapshotUnchanged(cur, p) {
			return cur, nil, replaceUnchanged, nil
		}
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.ReceivableSnapshot{}, nil, 0, err
		}
		p.Supersedes = carriedSupersedes(cur.Supersedes, p.Amount.Decimal)
		rows, err := qtx.SoftDeleteReceivableSnapshot(ctx, db.SoftDeleteReceivableSnapshotParams{
			ID: cur.ID, HouseholdID: p.HouseholdID, UpdatedBy: &user, Now: p.Now,
		})
		if err != nil {
			return db.ReceivableSnapshot{}, nil, 0, fmt.Errorf("archive receivable snapshot: %w", err)
		}
		if rows == 0 {
			return db.ReceivableSnapshot{}, nil, 0, ErrNotFound
		}
		id := cur.ID
		replacedID = &id
	case errors.Is(err, sql.ErrNoRows):
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.ReceivableSnapshot{}, nil, 0, err
		}
	default:
		return db.ReceivableSnapshot{}, nil, 0, fmt.Errorf("get receivable snapshot at month: %w", err)
	}
	snap, err := qtx.CreateReceivableSnapshot(ctx, p)
	if err != nil {
		return db.ReceivableSnapshot{}, nil, 0, mapSnapshotWriteErr("create receivable snapshot", err)
	}
	if replacedID != nil {
		return snap, replacedID, replaceReplaced, nil
	}
	return snap, nil, replaceInserted, nil
}

func replaceInvestmentSnapshot(ctx context.Context, qtx *db.Queries, user uuid.UUID, p db.CreateInvestmentSnapshotParams) (db.InvestmentSnapshot, *uuid.UUID, replaceOutcome, error) {
	var replacedID *uuid.UUID
	cur, err := qtx.GetInvestmentSnapshotAtMonth(ctx, db.GetInvestmentSnapshotAtMonthParams{
		InvestmentID: p.ID, YearMonth: p.YearMonth, HouseholdID: p.HouseholdID,
	})
	switch {
	case err == nil:
		if investmentSnapshotUnchanged(cur, p) {
			return cur, nil, replaceUnchanged, nil
		}
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.InvestmentSnapshot{}, nil, 0, err
		}
		p.Supersedes = carriedSupersedes(cur.Supersedes, p.Amount.Decimal)
		rows, err := qtx.SoftDeleteInvestmentSnapshot(ctx, db.SoftDeleteInvestmentSnapshotParams{
			ID: cur.ID, HouseholdID: p.HouseholdID, UpdatedBy: &user, Now: p.Now,
		})
		if err != nil {
			return db.InvestmentSnapshot{}, nil, 0, fmt.Errorf("archive investment snapshot: %w", err)
		}
		if rows == 0 {
			return db.InvestmentSnapshot{}, nil, 0, ErrNotFound
		}
		id := cur.ID
		replacedID = &id
	case errors.Is(err, sql.ErrNoRows):
		if err := checkAsOfInMonth(p.YearMonth.Time, dbtime.TimePtr(p.AsOfDate)); err != nil {
			return db.InvestmentSnapshot{}, nil, 0, err
		}
	default:
		return db.InvestmentSnapshot{}, nil, 0, fmt.Errorf("get investment snapshot at month: %w", err)
	}
	snap, err := qtx.CreateInvestmentSnapshot(ctx, p)
	if err != nil {
		return db.InvestmentSnapshot{}, nil, 0, mapSnapshotWriteErr("create investment snapshot", err)
	}
	if replacedID != nil {
		return snap, replacedID, replaceReplaced, nil
	}
	return snap, nil, replaceInserted, nil
}
