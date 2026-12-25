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

// FxRateRepo wraps the manual FX-rate table (ADR-0002). Rates are household-
// scoped; year_month + currency are the identity, so a duplicate create is a
// conflict (edit the existing rate instead).
type FxRateRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewFxRateRepo(pool *sql.DB, opts ...Option) *FxRateRepo {
	return &FxRateRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

type CreateFxRateParams struct {
	YearMonth time.Time
	Currency  string
	Rate      decimal.Decimal
}

func (r *FxRateRepo) CreateFxRate(ctx context.Context, p CreateFxRateParams) (*db.FxRate, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.CreateFxRate(ctx, db.CreateFxRateParams{
		HouseholdID: hid,
		YearMonth:   dbtime.NewDate(p.YearMonth),
		Currency:    p.Currency,
		Rate:        scaled.N8(p.Rate),
		CreatedBy:   &user,
		NewID:       uuid.New(),
		Now:         r.clock.Now(),
	})
	if err != nil {
		if dberr.IsUnique(err) {
			return nil, ErrFxRateExists
		}
		return nil, fmt.Errorf("create fx rate: %w", err)
	}
	return &row, nil
}

func (r *FxRateRepo) ListFxRates(ctx context.Context) ([]db.FxRate, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListFxRatesByHousehold(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list fx rates: %w", err)
	}
	if rows == nil {
		return []db.FxRate{}, nil
	}
	return rows, nil
}

func (r *FxRateRepo) UpdateFxRate(ctx context.Context, id uuid.UUID, rate decimal.Decimal) (*db.FxRate, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.UpdateFxRate(ctx, db.UpdateFxRateParams{
		ID: id, HouseholdID: hid, Rate: scaled.N8(rate), UpdatedBy: &user,
		Now: r.clock.Now(),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update fx rate: %w", err)
	}
	return &row, nil
}

func (r *FxRateRepo) DeleteFxRate(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteFxRate(ctx, db.SoftDeleteFxRateParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	if err != nil {
		return fmt.Errorf("soft delete fx rate: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// ListUsedForeignCurrencies returns the foreign currencies the household's live
// positions are recorded in (reporting currency excluded), sorted. It feeds the
// New-rate currency select; it is not limited to currencies missing a rate.
func (r *FxRateRepo) ListUsedForeignCurrencies(ctx context.Context) ([]string, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListUsedForeignCurrencies(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list used foreign currencies: %w", err)
	}
	if rows == nil {
		return []string{}, nil
	}
	return rows, nil
}
