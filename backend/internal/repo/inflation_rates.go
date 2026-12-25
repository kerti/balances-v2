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
	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// InflationRateRepo wraps the manual inflation-rate table (ADR-0048). Rates are
// household-scoped; year_month is the identity (one rate per month, no currency
// dimension), so a duplicate create is a conflict (edit the existing rate
// instead). The rate is an annualized percentage and may be negative (deflation).
type InflationRateRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewInflationRateRepo(pool *sql.DB, opts ...Option) *InflationRateRepo {
	return &InflationRateRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

type CreateInflationRateParams struct {
	YearMonth time.Time
	Rate      decimal.Decimal
}

func (r *InflationRateRepo) CreateInflationRate(ctx context.Context, p CreateInflationRateParams) (*db.InflationRate, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.CreateInflationRate(ctx, db.CreateInflationRateParams{
		HouseholdID: hid,
		YearMonth:   dbtime.NewDate(p.YearMonth),
		Rate:        scaled.N4(p.Rate),
		CreatedBy:   &user,
		NewID:       uuid.New(),
		Now:         r.clock.Now(),
	})
	if err != nil {
		if dberr.IsUnique(err) {
			return nil, ErrInflationRateExists
		}
		return nil, fmt.Errorf("create inflation rate: %w", err)
	}
	return &row, nil
}

func (r *InflationRateRepo) ListInflationRates(ctx context.Context) ([]db.InflationRate, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListInflationRatesByHousehold(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list inflation rates: %w", err)
	}
	if rows == nil {
		return []db.InflationRate{}, nil
	}
	return rows, nil
}

func (r *InflationRateRepo) UpdateInflationRate(ctx context.Context, id uuid.UUID, rate decimal.Decimal) (*db.InflationRate, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.UpdateInflationRate(ctx, db.UpdateInflationRateParams{
		ID: id, HouseholdID: hid, Rate: scaled.N4(rate), UpdatedBy: &user,
		Now: r.clock.Now(),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update inflation rate: %w", err)
	}
	return &row, nil
}

func (r *InflationRateRepo) DeleteInflationRate(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteInflationRate(ctx, db.SoftDeleteInflationRateParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	if err != nil {
		return fmt.Errorf("soft delete inflation rate: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}
