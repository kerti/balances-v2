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
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// AssetRepo wraps the generated queries with tenancy-aware methods for the
// Asset position group and its three subtypes (bank_account, property,
// vehicle — each in its own file). Asset snapshots, which share a table
// across all subtypes per ADR-0022, live here since they're not
// subtype-specific.
type AssetRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewAssetRepo(pool *sql.DB, opts ...Option) *AssetRepo {
	return &AssetRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

// ----- asset snapshots (shared across all subtypes) -----------------------

type CreateAssetSnapshotParams struct {
	AssetID     uuid.UUID
	YearMonth   time.Time
	Amount      decimal.Decimal
	Currency    string
	AsOfDate    *time.Time
	Description *string
}

type UpdateAssetSnapshotParams struct {
	SnapshotID  uuid.UUID
	Amount      decimal.Decimal
	Currency    string
	AsOfDate    *time.Time
	Description *string
}

func (r *AssetRepo) CreateAssetSnapshot(ctx context.Context, p CreateAssetSnapshotParams) (*db.AssetSnapshot, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("create asset snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	// The parent first: a position that is not the caller's is a 404 whatever
	// the date or the month say, so neither rule below can tell a foreign id
	// from a missing one.
	if _, err := qtx.GetAssetByID(ctx, db.GetAssetByIDParams{ID: p.AssetID, HouseholdID: hid}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("create asset snapshot: get asset: %w", err)
	}
	if err := checkAsOfInMonth(p.YearMonth, p.AsOfDate); err != nil {
		return nil, err
	}
	_, err = qtx.GetAssetSnapshotAtMonth(ctx, db.GetAssetSnapshotAtMonthParams{
		AssetID: p.AssetID, YearMonth: dbtime.NewDate(p.YearMonth), HouseholdID: hid,
	})
	if err := monthTaken("create asset snapshot: read month", err); err != nil {
		return nil, err
	}

	snap, err := qtx.CreateAssetSnapshot(ctx, db.CreateAssetSnapshotParams{
		ID:          p.AssetID,
		YearMonth:   dbtime.NewDate(p.YearMonth),
		Amount:      scaled.N4(p.Amount),
		Currency:    p.Currency,
		AsOfDate:    dbtime.DatePtr(p.AsOfDate),
		Description: p.Description,
		CreatedBy:   &user,
		HouseholdID: hid,
		NewID:       uuid.New(),
		Now:         tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("create asset snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create asset snapshot: commit: %w", err)
	}
	return &snap, nil
}

func (r *AssetRepo) ListAssetSnapshots(ctx context.Context, assetID uuid.UUID) ([]db.AssetSnapshot, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	return r.q.ListAssetSnapshotsForAsset(ctx, db.ListAssetSnapshotsForAssetParams{
		AssetID:     assetID,
		HouseholdID: hid,
	})
}

// UpdateAssetSnapshot replaces the live snapshot with the edited values
// (ADR-0058 §1): the old row is archived and a new one inserted in one
// transaction, so the snapshot's id changes and the response carries the
// displaced id. An edit that changes nothing writes nothing and returns the
// live row with a nil ReplacedID.
func (r *AssetRepo) UpdateAssetSnapshot(ctx context.Context, p UpdateAssetSnapshotParams) (*AssetSnapshotWrite, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("update asset snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	cur, err := qtx.GetAssetSnapshotByID(ctx, db.GetAssetSnapshotByIDParams{ID: p.SnapshotID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update asset snapshot: load: %w", err)
	}
	snap, replacedID, _, err := replaceAssetSnapshot(ctx, qtx, user, db.CreateAssetSnapshotParams{
		ID:          cur.AssetID,
		YearMonth:   cur.YearMonth,
		Amount:      scaled.N4(p.Amount),
		Currency:    p.Currency,
		AsOfDate:    dbtime.DatePtr(p.AsOfDate),
		Description: p.Description,
		CreatedBy:   &user,
		HouseholdID: hid,
		NewID:       uuid.New(),
		Now:         tx.Now,
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update asset snapshot: commit: %w", err)
	}
	return &AssetSnapshotWrite{AssetSnapshot: snap, ReplacedID: replacedID}, nil
}

func (r *AssetRepo) DeleteAssetSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteAssetSnapshot(ctx, db.SoftDeleteAssetSnapshotParams{
		ID:          snapshotID,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         r.clock.Now(),
	})
	if err != nil {
		return fmt.Errorf("soft delete snapshot: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SoftDeleteAsset is the shared delete path for any Asset subtype. Each
// subtype's repo file exposes a thin wrapper (DeleteBankAccount, etc.) that
// adds a subtype guard before calling this.
//
// The delete cascades to the asset's snapshots in one transaction
// (INV-SOFT-DELETE-05) so no child row outlives its parent as a live row.
// Children go first, while the parent is still live, so the cascade query
// keeps the same household + `deleted_at IS NULL` guard the single-snapshot
// delete uses; the parent UPDATE then decides the outcome, and a miss
// (wrong household, already deleted) rolls the cascade back with it.
func (r *AssetRepo) softDeleteAsset(ctx context.Context, id uuid.UUID) error {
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

	if _, err := qtx.CascadeSoftDeleteAssetSnapshots(ctx, db.CascadeSoftDeleteAssetSnapshotsParams{
		AssetID:     id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade soft delete asset snapshots: %w", err)
	}

	rows, err := qtx.SoftDeleteAsset(ctx, db.SoftDeleteAssetParams{
		ID:          id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	})
	if err != nil {
		return fmt.Errorf("soft delete asset: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit soft delete asset: %w", err)
	}
	return nil
}

// ----- helpers ------------------------------------------------------------

// currentUser returns (user_id, household_id) from request context, or
// ErrUnauthenticated if no user is attached.
func currentUser(ctx context.Context) (uuid.UUID, uuid.UUID, error) {
	u, ok := identity.UserFromContext(ctx)
	if !ok {
		return uuid.Nil, uuid.Nil, ErrUnauthenticated
	}
	return u.ID, u.HouseholdID, nil
}
