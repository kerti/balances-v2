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
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/snapshotamount"
)

// InvestmentRepo wraps the generated queries with tenancy-aware methods for
// the Investment position group and its subtypes (stock, mutual_fund, gold
// in M4.3a; bond, time_deposit in M4.3b — each in its own file). Investment
// snapshots, which share a table across all subtypes per ADR-0022, live here
// since the snapshot CRUD is not subtype-specific apart from the
// value-column XOR shape validated against the parent's subtype.
type InvestmentRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewInvestmentRepo(pool *sql.DB, opts ...Option) *InvestmentRepo {
	return &InvestmentRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

// ----- investment snapshots (shared across all subtypes) -----------------

type CreateInvestmentSnapshotParams struct {
	InvestmentID    uuid.UUID
	YearMonth       time.Time
	Amount          decimal.Decimal
	Currency        string
	Quantity        *decimal.Decimal
	PricePerUnit    *decimal.Decimal
	AccruedInterest *decimal.Decimal
	AsOfDate        *time.Time
	Description     *string
}

type UpdateInvestmentSnapshotParams struct {
	SnapshotID      uuid.UUID
	Amount          decimal.Decimal
	Currency        string
	Quantity        *decimal.Decimal
	PricePerUnit    *decimal.Decimal
	AccruedInterest *decimal.Decimal
	AsOfDate        *time.Time
	Description     *string
}

func (r *InvestmentRepo) CreateInvestmentSnapshot(ctx context.Context, p CreateInvestmentSnapshotParams) (*db.InvestmentSnapshot, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("create investment snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	// Look up parent's subtype so we can enforce the shape rule the DB CHECK
	// can't see ("stock => quantity+price; bond => accrued_interest").
	inv, err := qtx.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: p.InvestmentID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get investment for snapshot: %w", err)
	}
	// A time deposit's snapshots are confined to its term window (issue #62);
	// other subtypes are unbounded, so this is a no-op for them.
	bounds, err := positionBounds(ctx, qtx, inv)
	if err != nil {
		return nil, err
	}
	if err := bounds.checkSnapshotMonth(p.YearMonth); err != nil {
		return nil, err
	}
	// Derive before validating: a time deposit's accrued_interest is Value −
	// principal, so a client that omits it is not an invalid shape (#844).
	if p.AccruedInterest, err = bounds.accruedForSnapshot(p.Amount, p.AccruedInterest); err != nil {
		return nil, err
	}
	if err := validateInvestmentSnapshotShape(inv.Subtype, p.Quantity, p.PricePerUnit, p.AccruedInterest); err != nil {
		return nil, err
	}
	if p.Amount, err = storedSnapshotAmount(inv.Subtype, p.Amount, p.Quantity, p.PricePerUnit); err != nil {
		return nil, err
	}

	if err := checkAsOfInMonth(p.YearMonth, p.AsOfDate); err != nil {
		return nil, err
	}
	_, err = qtx.GetInvestmentSnapshotAtMonth(ctx, db.GetInvestmentSnapshotAtMonthParams{
		InvestmentID: p.InvestmentID, YearMonth: dbtime.NewDate(p.YearMonth), HouseholdID: hid,
	})
	if err := monthTaken("create investment snapshot: read month", err); err != nil {
		return nil, err
	}

	snap, err := qtx.CreateInvestmentSnapshot(ctx, db.CreateInvestmentSnapshotParams{
		ID:              p.InvestmentID,
		YearMonth:       dbtime.NewDate(p.YearMonth),
		Amount:          scaled.N4(p.Amount),
		Currency:        p.Currency,
		Quantity:        scaled.N8Ptr(p.Quantity),
		PricePerUnit:    scaled.N4Ptr(p.PricePerUnit),
		AccruedInterest: scaled.N4Ptr(p.AccruedInterest),
		AsOfDate:        dbtime.DatePtr(p.AsOfDate),
		Description:     p.Description,
		CreatedBy:       &user,
		HouseholdID:     hid,
		NewID:           uuid.New(),
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("create investment snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create investment snapshot: commit: %w", err)
	}
	return &snap, nil
}

func (r *InvestmentRepo) ListInvestmentSnapshots(ctx context.Context, investmentID uuid.UUID) ([]db.InvestmentSnapshot, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	return r.q.ListInvestmentSnapshotsForInvestment(ctx, db.ListInvestmentSnapshotsForInvestmentParams{
		InvestmentID: investmentID,
		HouseholdID:  hid,
	})
}

// UpdateInvestmentSnapshot replaces the live snapshot with the edited values
// (ADR-0058 §1): the old row is archived and a new one inserted in one
// transaction, so the snapshot id changes and the response carries the displaced
// id. An edit that changes nothing writes nothing and returns the live row with
// a nil ReplacedID.
func (r *InvestmentRepo) UpdateInvestmentSnapshot(ctx context.Context, p UpdateInvestmentSnapshotParams) (*InvestmentSnapshotWrite, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	// Validate shape against the existing snapshot's parent subtype. Both
	// lookups are household-scoped, so a cross-tenant update reaches the
	// first ErrNotFound here.
	existing, err := r.q.GetInvestmentSnapshotByID(ctx, db.GetInvestmentSnapshotByIDParams{ID: p.SnapshotID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get investment snapshot: %w", err)
	}
	inv, err := r.q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: existing.InvestmentID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get parent investment: %w", err)
	}
	// year_month is immutable on update, so this can only fire on a row that
	// already sits outside the term (e.g. legacy data) — we decline to bless it
	// rather than silently re-save it (issue #62). No-op for non-time-deposits.
	bounds, err := positionBounds(ctx, r.q, inv)
	if err != nil {
		return nil, err
	}
	if err := bounds.checkSnapshotMonth(existing.YearMonth.Time); err != nil {
		return nil, err
	}
	if p.AccruedInterest, err = bounds.accruedForSnapshot(p.Amount, p.AccruedInterest); err != nil {
		return nil, err
	}
	if err := validateInvestmentSnapshotShape(inv.Subtype, p.Quantity, p.PricePerUnit, p.AccruedInterest); err != nil {
		return nil, err
	}
	if p.Amount, err = storedSnapshotAmount(inv.Subtype, p.Amount, p.Quantity, p.PricePerUnit); err != nil {
		return nil, err
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("update investment snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	snap, replacedID, _, err := replaceInvestmentSnapshot(ctx, r.q.WithTx(tx.Tx), user, db.CreateInvestmentSnapshotParams{
		ID:              existing.InvestmentID,
		YearMonth:       existing.YearMonth,
		Amount:          scaled.N4(p.Amount),
		Currency:        p.Currency,
		Quantity:        scaled.N8Ptr(p.Quantity),
		PricePerUnit:    scaled.N4Ptr(p.PricePerUnit),
		AccruedInterest: scaled.N4Ptr(p.AccruedInterest),
		AsOfDate:        dbtime.DatePtr(p.AsOfDate),
		Description:     p.Description,
		CreatedBy:       &user,
		HouseholdID:     hid,
		NewID:           uuid.New(),
		Now:             tx.Now,
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update investment snapshot: commit: %w", err)
	}
	return &InvestmentSnapshotWrite{InvestmentSnapshot: snap, ReplacedID: replacedID}, nil
}

func (r *InvestmentRepo) DeleteInvestmentSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteInvestmentSnapshot(ctx, db.SoftDeleteInvestmentSnapshotParams{
		ID:          snapshotID,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         r.clock.Now(),
	})
	if err != nil {
		return fmt.Errorf("soft delete investment snapshot: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// softDeleteInvestment is the shared delete path for any Investment subtype.
// Each subtype's repo file exposes a thin wrapper (DeleteStock, etc.) that
// adds a subtype guard before calling this.
//
// The delete cascades to both of an investment's child tables — snapshots and
// transactions — in one transaction (INV-SOFT-DELETE-05); see softDeleteAsset
// for why the children go first. Transactions are the table the confirmed
// #575 orphan lived in.
func (r *InvestmentRepo) softDeleteInvestment(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	if _, err := qtx.CascadeSoftDeleteInvestmentSnapshots(ctx, db.CascadeSoftDeleteInvestmentSnapshotsParams{
		InvestmentID: id,
		HouseholdID:  hid,
		UpdatedBy:    &user,
		Now:          tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade soft delete investment snapshots: %w", err)
	}
	if _, err := qtx.CascadeSoftDeleteInvestmentTransactions(ctx, db.CascadeSoftDeleteInvestmentTransactionsParams{
		InvestmentID: id,
		HouseholdID:  hid,
		UpdatedBy:    &user,
		Now:          tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade soft delete investment transactions: %w", err)
	}

	rows, err := qtx.SoftDeleteInvestment(ctx, db.SoftDeleteInvestmentParams{
		ID:          id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	})
	if err != nil {
		return fmt.Errorf("soft delete investment: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit soft delete investment: %w", err)
	}
	return nil
}

// storedSnapshotAmount is the amount a snapshot is stored with. A stock, mutual
// fund or gold snapshot's amount is always quantity × price_per_unit, whatever
// the client sent (#968); the other subtypes store what they were given. Call it
// after validateInvestmentSnapshotShape, which guarantees both factors are set.
// A product wider than the amount column's range is ErrValueOutOfRange (422), not
// a figure the database is left to refuse.
func storedSnapshotAmount(subtype string, amount decimal.Decimal, quantity, pricePerUnit *decimal.Decimal) (decimal.Decimal, error) {
	switch subtype {
	case "stock", "mutual_fund", "gold":
		return snapshotamount.QuantityPriceChecked(*quantity, *pricePerUnit)
	}
	return amount, nil
}

// validateInvestmentSnapshotShape enforces the subtype→shape mapping that
// the DB's CHECK constraint can't express (ADR-0022).
func validateInvestmentSnapshotShape(subtype string, quantity, pricePerUnit, accruedInterest *decimal.Decimal) error {
	switch subtype {
	case "stock", "mutual_fund", "gold":
		if quantity == nil || pricePerUnit == nil {
			return fmt.Errorf("%w: %s requires quantity and price_per_unit", ErrInvalidSnapshotShape, subtype)
		}
		if accruedInterest != nil {
			return fmt.Errorf("%w: %s must not have accrued_interest", ErrInvalidSnapshotShape, subtype)
		}
	case "bond", "time_deposit":
		if accruedInterest == nil {
			return fmt.Errorf("%w: %s requires accrued_interest", ErrInvalidSnapshotShape, subtype)
		}
		if quantity != nil || pricePerUnit != nil {
			return fmt.Errorf("%w: %s must not have quantity or price_per_unit", ErrInvalidSnapshotShape, subtype)
		}
	default:
		return fmt.Errorf("%w: unknown subtype %q", ErrInvalidSnapshotShape, subtype)
	}
	return nil
}
