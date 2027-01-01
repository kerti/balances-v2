package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// ptr returns a pointer to a decimal, for the nullable income-statement
// columns that the engine always computes a value for.
func ptr(d decimal.Decimal) *decimal.Decimal { return &d }

// reportEngineVersion is stamped into every materialized report row. Bump it on
// any engine-logic or report-schema change whose output differs for unchanged
// inputs — the data-driven watermark can't see those, so needsRegen also
// regenerates when a row's stamp doesn't match. Rows from before the stamp
// existed read as NULL and always regenerate.
// v4 (migration 00014): per-risk investment return + per-bucket closing
// investment value + new-money investment_placement materialized for the
// investment-performance breakdown (ADR-0048 amendment).
// v5 (migration 00015): the Write-Off term joins the comprehensive-income
// identity and asset_value_change stops absorbing the termination month, so
// derived_living_expenses changes for any household holding a terminated
// Position (ADR-0052).
// v6 (migration 00016): the Tracking Change term joins the identity, so
// derived_living_expenses changes for any household holding a Position declared
// `newly_tracked` or terminated `untracked` (ADR-0053). Both declarations are
// opt-in and default to today's behaviour, so a household that makes neither
// sees identical figures — but the stamp still has to move, because the column
// set did and every row must be rewritten to carry it.
// v7: no figure changed. The watermark missed Income and Investment Transactions
// dated after the 1st of the latest month (#1120), so stored rows may be stale
// with nothing left to reveal it; the bump rewrites them once.
const reportEngineVersion int32 = 7

// ErrReportFigureOverflow is a materialised figure wider than its column's
// 14-integer-digit range (ADR-0060 R1): a sum of capped inputs (several Positions
// near the 12-digit input cap, or a large FX rate) that no longer fits. The
// regeneration fails with nothing stored, so every read of that Household's
// reports is a 500 until an input is edited. Deliberately not errs.ErrValueOutOfRange:
// the user's last edit was valid, so this is no client 422, and it must never be
// a wrapped or rounded figure.
var ErrReportFigureOverflow = errors.New("repo: a monthly report figure overflows its column")

// MonthlyReportRepo serves the materialized monthly net-worth report (ADR-0006).
// Reads are lazy: ListReports / GetReport regenerate the household's rows when
// the inputs are newer than what's materialized, then return the cached rows.
// The compute itself lives in the pure engine (monthly_reports_engine.go); this
// type only fetches inputs, decides staleness, and upserts.
type MonthlyReportRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewMonthlyReportRepo(pool *sql.DB, opts ...Option) *MonthlyReportRepo {
	return &MonthlyReportRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

// ListReports refreshes the household's reports if stale, then returns them
// ascending by month.
func (r *MonthlyReportRepo) ListReports(ctx context.Context) ([]db.MonthlyReport, error) {
	uid, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.refresh(ctx, uid, hid); err != nil {
		return nil, err
	}
	rows, err := r.q.ListMonthlyReports(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list monthly reports: %w", err)
	}
	if rows == nil {
		return []db.MonthlyReport{}, nil
	}
	return rows, nil
}

// ReportingCurrency returns the household's reporting currency, which the
// dashboard needs to format the (single-currency, slice-1) aggregates.
func (r *MonthlyReportRepo) ReportingCurrency(ctx context.Context) (string, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return "", err
	}
	hh, err := r.q.GetHouseholdByID(ctx, hid)
	if err != nil {
		return "", fmt.Errorf("get household: %w", err)
	}
	return hh.ReportingCurrency, nil
}

// GetReport refreshes if stale, then returns a single month (ErrNotFound when
// the month is outside the reportable range).
func (r *MonthlyReportRepo) GetReport(ctx context.Context, yearMonth time.Time) (*db.MonthlyReport, error) {
	uid, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.refresh(ctx, uid, hid); err != nil {
		return nil, err
	}
	row, err := r.q.GetMonthlyReport(ctx, db.GetMonthlyReportParams{
		HouseholdID: hid,
		YearMonth:   dbtime.NewDate(monthFromIndex(monthIndex(yearMonth))),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get monthly report: %w", err)
	}
	return &row, nil
}

// ReportInflation returns the household's manual inflation series (annualized %
// per month, ADR-0048) plus the assumed_annual_inflation fallback setting — the
// Fund Resilience inputs for the PDF statistics panel (#412). Both are read in
// one call so the report handler makes a single round-trip for the panel.
func (r *MonthlyReportRepo) ReportInflation(ctx context.Context) ([]db.InflationRate, decimal.Decimal, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, decimal.Zero, err
	}
	rates, err := r.q.ListInflationRatesByHousehold(ctx, hid)
	if err != nil {
		return nil, decimal.Zero, fmt.Errorf("list inflation rates: %w", err)
	}
	hh, err := r.q.GetHouseholdByID(ctx, hid)
	if err != nil {
		return nil, decimal.Zero, fmt.Errorf("get household: %w", err)
	}
	return rates, hh.AssumedAnnualInflation.Decimal, nil
}

// Members returns the household's users, for resolving position-owner and
// per-member cash-flow labels in the PDF report (ADR-0045).
func (r *MonthlyReportRepo) Members(ctx context.Context) ([]db.User, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	return r.q.ListUsersByHousehold(ctx, hid)
}

// GetPositionDetail resolves every active position's value at yearMonth —
// the itemized breakdown behind the PDF export (ADR-0045). Refreshes
// materialized reports first, same as GetReport, so the aggregate totals and
// this itemized breakdown are backed by the same staleness/carry-forward pass
// (INV-FINANCE-18). ErrNotFound when the month is outside the reportable
// range, mirroring GetReport. Nothing here is persisted — computed fresh on
// every read, unlike the materialized report rows.
func (r *MonthlyReportRepo) GetPositionDetail(ctx context.Context, yearMonth time.Time) ([]PositionDetail, error) {
	uid, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.refresh(ctx, uid, hid); err != nil {
		return nil, err
	}
	target := monthFromIndex(monthIndex(yearMonth))
	if _, err := r.q.GetMonthlyReport(ctx, db.GetMonthlyReportParams{HouseholdID: hid, YearMonth: dbtime.NewDate(target)}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get monthly report for position detail: %w", err)
	}
	currentMonth, err := r.currentMonth(ctx, uid)
	if err != nil {
		return nil, err
	}
	in, err := r.loadEngineInput(ctx, hid, currentMonth)
	if err != nil {
		return nil, err
	}
	return generatePositionDetail(in, target), nil
}

// refresh regenerates and upserts the household's reports when the materialized
// rows are stale or the month range changed.
//
// It returns the freshly generated months (the same ones it materializes), so a
// caller that wants an in-memory view of the engine's output reads the very pass
// that produced the stored rows rather than running the engine a second time.
func (r *MonthlyReportRepo) refresh(ctx context.Context, uid, hid uuid.UUID) ([]monthlyReportData, error) {
	asOf := r.clock.Now() // before the inputs are read, see writeReports
	currentMonth, err := r.currentMonth(ctx, uid)
	if err != nil {
		return nil, err
	}
	in, err := r.loadEngineInput(ctx, hid, currentMonth)
	if err != nil {
		return nil, err
	}
	reports := generateMonthlyReports(in)
	if len(reports) == 0 {
		return nil, nil // no snapshot data — nothing to materialize
	}
	first := reports[0].yearMonth
	last := reports[len(reports)-1].yearMonth

	inputs, err := r.q.MaxReportInputUpdatedAt(ctx, db.MaxReportInputUpdatedAtParams{
		HouseholdID: hid,
		YearMonth:   dbtime.NewDate(last),
	})
	if err != nil {
		return nil, fmt.Errorf("report staleness watermark: %w", err)
	}
	watermark, err := reportInputWatermark(inputs)
	if err != nil {
		return nil, fmt.Errorf("report input watermark: %w", err)
	}
	existing, err := r.q.ListMonthlyReports(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list monthly reports: %w", err)
	}
	if !needsRegen(reports, existing, watermark) {
		return reports, nil
	}
	return reports, r.writeReports(ctx, hid, first, last, reports, asOf)
}

// reportInputWatermark is the newest updated_at across the twelve inputs the
// query returns one column each for. An input with no rows is NULL and is
// skipped (SQLite's multi-argument max() would
// turn the whole answer NULL, which is why the maximum is taken here, ADR-0060
// R5). A household with no inputs at all reads as the epoch, so no stored
// report is stale on that account.
func reportInputWatermark(in db.MaxReportInputUpdatedAtRow) (dbtime.Instant, error) {
	newest := dbtime.Instant{Time: time.Unix(0, 0).UTC(), Valid: true}
	for _, text := range []string{
		in.AssetSnapshotsAt, in.LiabilitySnapshotsAt, in.ReceivableSnapshotsAt, in.InvestmentSnapshotsAt,
		in.IncomeAt, in.InvestmentTransactionsAt, in.FxRatesAt,
		in.AssetsAt, in.LiabilitiesAt, in.ReceivablesAt, in.InvestmentsAt, in.HouseholdsAt,
	} {
		// The query returns each maximum as text, '' for an input with no rows.
		if text == "" {
			continue
		}
		var at dbtime.Instant
		if err := at.Scan(text); err != nil {
			return dbtime.Instant{}, err
		}
		if at.Time.After(newest.Time) {
			newest = at
		}
	}
	return newest, nil
}

// needsRegen is the coarse-but-correct slice-1 staleness check: regenerate the
// whole household when the materialized month set differs from the engine's,
// any materialized row is not newer than the input watermark, or any row was
// written by a different engine version (ADR-0006 conservative rule —
// over-regenerates cheaply for one household, never serves stale). Equality
// counts as stale: instants are coarse (ADR-0060 R3) and a regeneration and an
// input write in the same instant must not read as fresh, at worst one extra
// regeneration.
func needsRegen(reports []monthlyReportData, existing []db.MonthlyReport, watermark dbtime.Instant) bool {
	if len(existing) != len(reports) {
		return true
	}
	have := make(map[int]dbtime.Instant, len(existing))
	for _, e := range existing {
		if e.EngineVersion == nil || *e.EngineVersion != reportEngineVersion {
			return true
		}
		have[monthIndex(e.YearMonth.Time)] = e.GeneratedAt
	}
	for _, rep := range reports {
		gen, ok := have[monthIndex(rep.yearMonth)]
		if !ok {
			return true
		}
		if !gen.Valid || !gen.Time.After(watermark.Time) {
			return true
		}
	}
	return false
}

// writeReports prunes out-of-range cache rows and upserts every generated month
// in one transaction. asOf becomes generated_at and must be read before the
// inputs were: an input written while the engine ran is then newer than the
// stamp and regenerates on the next read. The transaction's own instant would
// mark the report fresh without it.
func (r *MonthlyReportRepo) writeReports(ctx context.Context, hid uuid.UUID, first, last time.Time, reports []monthlyReportData, asOf dbtime.Instant) error {
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return fmt.Errorf("begin report write: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	if err := qtx.DeleteMonthlyReportsOutsideRange(ctx, db.DeleteMonthlyReportsOutsideRangeParams{
		HouseholdID: hid,
		YearMonth:   dbtime.NewDate(first),
		YearMonth_2: dbtime.NewDate(last),
	}); err != nil {
		return fmt.Errorf("prune monthly reports: %w", err)
	}
	for _, rep := range reports {
		params, err := buildUpsertParams(hid, rep, asOf)
		if err != nil {
			return err
		}
		if _, err := qtx.UpsertMonthlyReport(ctx, params); err != nil {
			return fmt.Errorf("upsert monthly report: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit report write: %w", err)
	}
	return nil
}

// writeReport upserts a single month without pruning — the per-month rebuild
// path (RebuildMonth), where neighbouring cached months must stay intact.
// asOf is as in writeReports.
func (r *MonthlyReportRepo) writeReport(ctx context.Context, hid uuid.UUID, rep monthlyReportData, asOf dbtime.Instant) error {
	params, err := buildUpsertParams(hid, rep, asOf)
	if err != nil {
		return err
	}
	if _, err := r.q.UpsertMonthlyReport(ctx, params); err != nil {
		return fmt.Errorf("upsert monthly report: %w", err)
	}
	return nil
}

// buildUpsertParams marshals one generated month into upsert params. The
// income-statement columns are always-computed except on the first-month
// baseline, where investment_return/asset_value_change/living_expenses stay nil
// (ADR-0006).
func buildUpsertParams(hid uuid.UUID, rep monthlyReportData, asOf dbtime.Instant) (db.UpsertMonthlyReportParams, error) {
	ub, err := json.Marshal(rep.userBreakdowns)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal user breakdowns: %w", err)
	}
	stale, err := json.Marshal(rep.stalePositions)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal stale positions: %w", err)
	}
	fxUsed, err := json.Marshal(rep.fxRatesUsed)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal fx rates used: %w", err)
	}
	missingFx, err := json.Marshal(rep.missingFx)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal missing fx: %w", err)
	}
	writeOffPos, err := json.Marshal(rep.writeOffPositions)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal write-off positions: %w", err)
	}
	unsettled, err := json.Marshal(rep.unsettledTerminations)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal unsettled terminations: %w", err)
	}
	trackingChangePos, err := json.Marshal(rep.trackingChangePositions)
	if err != nil {
		return db.UpsertMonthlyReportParams{}, fmt.Errorf("marshal tracking-change positions: %w", err)
	}
	params := db.UpsertMonthlyReportParams{
		HouseholdID:           hid,
		YearMonth:             dbtime.NewDate(rep.yearMonth),
		NwTotal:               scaled.N4(rep.nwTotal),
		NwAssets:              scaled.N4(rep.nwAssets),
		NwLiabilities:         scaled.N4(rep.nwLiabilities),
		NwReceivables:         scaled.N4(rep.nwReceivables),
		NwInvestments:         scaled.N4(rep.nwInvestments),
		EarnedIncomeTotal:     scaled.N4Ptr(ptr(rep.earnedIncome.total)),
		EarnedIncomeSalary:    scaled.N4Ptr(ptr(rep.earnedIncome.salary)),
		EarnedIncomeBusiness:  scaled.N4Ptr(ptr(rep.earnedIncome.business)),
		EarnedIncomeRental:    scaled.N4Ptr(ptr(rep.earnedIncome.rental)),
		EarnedIncomePension:   scaled.N4Ptr(ptr(rep.earnedIncome.pension)),
		EarnedIncomeInterest:  scaled.N4Ptr(ptr(rep.earnedIncome.interest)),
		EarnedIncomeGift:      scaled.N4Ptr(ptr(rep.earnedIncome.gift)),
		EarnedIncomeTaxRefund: scaled.N4Ptr(ptr(rep.earnedIncome.taxRefund)),
		EarnedIncomeInsurance: scaled.N4Ptr(ptr(rep.earnedIncome.insurance)),
		EarnedIncomeOther:     scaled.N4Ptr(ptr(rep.earnedIncome.other)),

		EarnedIncomeTotalRoutine:    scaled.N4Ptr(ptr(rep.earnedIncome.totalRoutine)),
		EarnedIncomeRentalRoutine:   scaled.N4Ptr(ptr(rep.earnedIncome.rentalRoutine)),
		EarnedIncomePensionRoutine:  scaled.N4Ptr(ptr(rep.earnedIncome.pensionRoutine)),
		EarnedIncomeInterestRoutine: scaled.N4Ptr(ptr(rep.earnedIncome.interestRoutine)),
		AssetValueChange:            scaled.N4Ptr(rep.assetValueChange), // nil on baseline
		WriteOffs:                   scaled.N4Ptr(rep.writeOffs),        // nil on baseline
		TrackingChanges:             scaled.N4Ptr(rep.trackingChanges),  // nil on baseline
		DerivedLivingExpenses:       scaled.N4Ptr(rep.livingExpenses),   // nil on baseline
		UserBreakdowns:              ub,
		StalePositions:              stale,
		// All three lists are NOT NULL DEFAULT '[]' columns: written on every
		// month, empty when there is nothing to report (ADR-0052 §4/§7,
		// ADR-0053 §1).
		WriteOffPositions:       writeOffPos,
		TrackingChangePositions: trackingChangePos,
		UnsettledTerminations:   unsettled,
		FxRatesUsed:             fxUsed,
		MissingFx:               missingFx,

		// Closing invested value per bucket — set on every month (a stock; seeds
		// next month's opening rate base). Total is NwInvestments (ADR-0048
		// amendment / INV-FINANCE-29).
		InvestmentValueStock:       scaled.N4Ptr(ptr(rep.investmentValue.stock)),
		InvestmentValueMutualFund:  scaled.N4Ptr(ptr(rep.investmentValue.mutualFund)),
		InvestmentValueBond:        scaled.N4Ptr(ptr(rep.investmentValue.bond)),
		InvestmentValueGold:        scaled.N4Ptr(ptr(rep.investmentValue.gold)),
		InvestmentValueTimeDeposit: scaled.N4Ptr(ptr(rep.investmentValue.timeDeposit)),
		InvestmentValueLow:         scaled.N4Ptr(ptr(rep.investmentValue.low)),
		InvestmentValueMedium:      scaled.N4Ptr(ptr(rep.investmentValue.medium)),
		InvestmentValueHigh:        scaled.N4Ptr(ptr(rep.investmentValue.high)),
		NewID:                      uuid.New(),
		Now:                        asOf,
	}
	ev := reportEngineVersion
	params.EngineVersion = &ev
	if rep.investmentReturn != nil { // suppressed on the baseline month
		params.InvestmentReturnTotal = scaled.N4Ptr(ptr(rep.investmentReturn.total))
		params.InvestmentReturnStock = scaled.N4Ptr(ptr(rep.investmentReturn.stock))
		params.InvestmentReturnMutualFund = scaled.N4Ptr(ptr(rep.investmentReturn.mutualFund))
		params.InvestmentReturnBond = scaled.N4Ptr(ptr(rep.investmentReturn.bond))
		params.InvestmentReturnGold = scaled.N4Ptr(ptr(rep.investmentReturn.gold))
		params.InvestmentReturnTimeDeposit = scaled.N4Ptr(ptr(rep.investmentReturn.timeDeposit))
		// Per-risk return mirrors per-subtype: nil on baseline, set on flow months
		// (INV-FINANCE-29's risk partition).
		params.InvestmentReturnLow = scaled.N4Ptr(ptr(rep.investmentReturn.low))
		params.InvestmentReturnMedium = scaled.N4Ptr(ptr(rep.investmentReturn.medium))
		params.InvestmentReturnHigh = scaled.N4Ptr(ptr(rep.investmentReturn.high))
	}
	params.PassiveCouponCash = scaled.N4Ptr(rep.passiveCouponCash)     // nil on baseline
	params.InvestmentPlacement = scaled.N4Ptr(rep.investmentPlacement) // nil on baseline
	if err := checkReportFigures(params); err != nil {
		return db.UpsertMonthlyReportParams{}, err
	}
	return params, nil
}

// checkReportFigures refuses a month whose any decimal figure is outside the
// report range (scaled.Report: 14 integer digits, 4 decimals), naming the figure
// and the month, never its value. It walks the params, so a figure added later is
// checked without a second list to keep in step.
func checkReportFigures(p db.UpsertMonthlyReportParams) error {
	v := reflect.ValueOf(p)
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() == reflect.Pointer {
			if f.IsNil() {
				continue
			}
			f = f.Elem()
		}
		n, ok := f.Interface().(scaled.Num4)
		if !ok {
			continue
		}
		d := n.Decimal
		// scaled's refusal is errs.ErrValueOutOfRange, a client 422, so it is left
		// out of the chain: only ErrReportFigureOverflow wraps.
		if scaled.Report.Check(d) != nil {
			return fmt.Errorf("%w: %s for %s", ErrReportFigureOverflow,
				v.Type().Field(i).Name, p.YearMonth.Format("2006-01"))
		}
	}
	return nil
}

// RebuildAll forces a full regeneration of the household's reports, ignoring the
// staleness watermark (ADR-0006 manual rebuild, household scope). The escape
// hatch for changes the data-driven watermark can't see — engine code changes
// and FX corrections that should propagate across history. Mirrors refresh's
// no-data behaviour: with no inputs there's nothing to materialize.
func (r *MonthlyReportRepo) RebuildAll(ctx context.Context) error {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	asOf := r.clock.Now()
	reports, err := r.generate(ctx, hid)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return nil
	}
	return r.writeReports(ctx, hid, reports[0].yearMonth, reports[len(reports)-1].yearMonth, reports, asOf)
}

// RebuildMonth forces regeneration of a single month, ignoring staleness
// (ADR-0006 manual rebuild, per-month scope — surgical fixes). Carry-forward
// means the recompute still reads every input ≤ M; only the one row is
// rewritten, so neighbouring cached months are untouched. ErrNotFound when the
// month falls outside the reportable range.
func (r *MonthlyReportRepo) RebuildMonth(ctx context.Context, yearMonth time.Time) error {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	asOf := r.clock.Now()
	reports, err := r.generate(ctx, hid)
	if err != nil {
		return err
	}
	target := monthFromIndex(monthIndex(yearMonth))
	for _, rep := range reports {
		if rep.yearMonth.Equal(target) {
			return r.writeReport(ctx, hid, rep, asOf)
		}
	}
	return ErrNotFound
}

// generate loads the engine input for the household's current month and runs
// the pure engine. Shared by the two rebuild paths.
func (r *MonthlyReportRepo) generate(ctx context.Context, hid uuid.UUID) ([]monthlyReportData, error) {
	uid, _, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	currentMonth, err := r.currentMonth(ctx, uid)
	if err != nil {
		return nil, err
	}
	in, err := r.loadEngineInput(ctx, hid, currentMonth)
	if err != nil {
		return nil, err
	}
	return generateMonthlyReports(in), nil
}

// currentMonth is the first of the month containing the clock's instant in the
// requesting user's time zone (ADR-0006).
func (r *MonthlyReportRepo) currentMonth(ctx context.Context, uid uuid.UUID) (time.Time, error) {
	return currentMonthIn(ctx, r.q, r.clock, uid)
}

// currentMonthIn is the one place "this month" is decided: the first of the
// month containing the clock's instant in the user's time zone. A bad/unknown
// zone falls back to UTC rather than failing the dashboard. The reports and the
// Tags page's taggable items share it, so a database session's zone (what
// CURRENT_DATE used) never decides the month (ADR-0060 R2).
func currentMonthIn(ctx context.Context, q *db.Queries, clock dbtx.Clock, uid uuid.UUID) (time.Time, error) {
	u, err := q.GetUserByID(ctx, uid)
	if err != nil {
		return time.Time{}, fmt.Errorf("load user for time zone: %w", err)
	}
	loc, err := time.LoadLocation(u.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	now := clock.Time().In(loc)
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), nil
}

// loadEngineInput fetches the household's positions, snapshots, and members and
// shapes them for the pure engine.
func (r *MonthlyReportRepo) loadEngineInput(ctx context.Context, hid uuid.UUID, currentMonth time.Time) (reportEngineInput, error) {
	in := reportEngineInput{currentMonth: currentMonth}

	assets, err := r.q.ListAssetsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list assets for report: %w", err)
	}
	for _, a := range assets {
		in.positions = append(in.positions, reportPosition{
			id: a.ID, name: a.DisplayName, group: groupAsset, subtype: a.Subtype, status: a.Status,
			entryType:     a.EntryType,
			ownershipType: a.OwnershipType,
			soleOwnerID:   a.SoleOwnerUserID, terminatedAt: dbtime.TimePtr(a.TerminatedAt), tagID: a.TagID,
		})
	}
	liabilities, err := r.q.ListLiabilitiesForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list liabilities for report: %w", err)
	}
	for _, l := range liabilities {
		in.positions = append(in.positions, reportPosition{
			id: l.ID, name: l.DisplayName, group: groupLiability, subtype: l.Subtype, status: l.Status,
			entryType:     l.EntryType,
			ownershipType: l.OwnershipType,
			soleOwnerID:   l.SoleOwnerUserID, terminatedAt: dbtime.TimePtr(l.TerminatedAt), tagID: l.TagID,
		})
	}
	receivables, err := r.q.ListReceivablesForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list receivables for report: %w", err)
	}
	for _, rc := range receivables {
		in.positions = append(in.positions, reportPosition{
			id: rc.ID, name: rc.DisplayName, group: groupReceivable, status: rc.Status,
			entryType:     rc.EntryType,
			ownershipType: rc.OwnershipType,
			soleOwnerID:   rc.SoleOwnerUserID, terminatedAt: dbtime.TimePtr(rc.TerminatedAt), tagID: rc.TagID,
		})
	}
	investments, err := r.q.ListInvestmentsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list investments for report: %w", err)
	}
	for _, i := range investments {
		p := reportPosition{
			id: i.ID, name: i.DisplayName, group: groupInvestment, subtype: i.Subtype, ownershipType: i.OwnershipType,
			// status was not read here before ADR-0053: Investment took no write-off
			// status, so nonCashTerminal never consulted it. `untracked` is available
			// to every group, so the exit-side Tracking Change needs it.
			status:      i.Status,
			entryType:   i.EntryType,
			riskProfile: i.RiskProfile,
			soleOwnerID: i.SoleOwnerUserID, terminatedAt: dbtime.TimePtr(i.TerminatedAt), tagID: i.TagID,
			rolledFrom:        i.RolledFromInvestmentID,
			couponDisposition: i.CouponDisposition,
		}
		// TimeDeposit placement cash_in (issue #27): the principal + placement
		// date feed the engine's synthetic flow so the placement month nets to 0
		// return. Other subtypes record a real Buy instead, so these stay nil.
		// A rolled-over TD is funded by its predecessor's maturity instead — the
		// engine routes that terminal value here as cash_in, so it takes no
		// synthetic TdPrincipal placement (which would understate the rolled-in
		// interest and double-count against the rollover cash_in).
		tdPrincipal, err := scaled.OptDec4(i.TdPrincipal)
		if err != nil {
			return reportEngineInput{}, fmt.Errorf("read time deposit principal: %w", err)
		}
		tdPlacement, err := dbtime.OptDate(i.TdPlacementDate)
		if err != nil {
			return reportEngineInput{}, fmt.Errorf("read time deposit placement date: %w", err)
		}
		if i.Subtype == "time_deposit" && i.RolledFromInvestmentID == nil &&
			tdPrincipal != nil && tdPlacement != nil {
			p.placementAmount = tdPrincipal
			p.placementMonth = tdPlacement
			p.currency = i.NativeCurrency
		}
		in.positions = append(in.positions, p)
	}

	asnaps, err := r.q.ListAssetSnapshotsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list asset snapshots for report: %w", err)
	}
	for _, s := range asnaps {
		in.snapshots = append(in.snapshots, reportSnapshot{positionID: s.PositionID, yearMonth: s.YearMonth.Time, amount: s.Amount.Decimal, currency: s.Currency})
	}
	lsnaps, err := r.q.ListLiabilitySnapshotsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list liability snapshots for report: %w", err)
	}
	for _, s := range lsnaps {
		in.snapshots = append(in.snapshots, reportSnapshot{positionID: s.PositionID, yearMonth: s.YearMonth.Time, amount: s.Amount.Decimal, currency: s.Currency})
	}
	rsnaps, err := r.q.ListReceivableSnapshotsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list receivable snapshots for report: %w", err)
	}
	for _, s := range rsnaps {
		in.snapshots = append(in.snapshots, reportSnapshot{positionID: s.PositionID, yearMonth: s.YearMonth.Time, amount: s.Amount.Decimal, currency: s.Currency})
	}
	isnaps, err := r.q.ListInvestmentSnapshotsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list investment snapshots for report: %w", err)
	}
	for _, s := range isnaps {
		in.snapshots = append(in.snapshots, reportSnapshot{positionID: s.PositionID, yearMonth: s.YearMonth.Time, amount: s.Amount.Decimal, currency: s.Currency})
	}

	incomes, err := r.q.ListIncomeForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list income for report: %w", err)
	}
	for _, inc := range incomes {
		in.income = append(in.income, reportIncome{
			yearMonth: inc.Date.Time, amount: inc.Amount.Decimal, currency: inc.Currency, category: inc.Category,
			regularity:    inc.Regularity,
			ownershipType: inc.OwnershipType, soleOwnerID: inc.SoleOwnerUserID,
		})
	}

	txns, err := r.q.ListInvestmentTransactionsForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list investment transactions for report: %w", err)
	}
	for _, t := range txns {
		in.transactions = append(in.transactions, reportTransaction{
			investmentID: t.InvestmentID, yearMonth: t.TransactionDate.Time, currency: t.Currency, txnType: t.TransactionType,
			amount: t.Amount.Dec(), quantity: t.Quantity.Dec(),
			principalAmount: t.PrincipalAmount.Dec(), interestAmount: t.InterestAmount.Dec(),
			principalDisposition: t.PrincipalDisposition, interestDisposition: t.InterestDisposition,
		})
	}

	users, err := r.q.ListUsersByHousehold(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list household members for report: %w", err)
	}
	for _, u := range users {
		in.members = append(in.members, u.ID)
	}

	hh, err := r.q.GetHouseholdByID(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("get household for report: %w", err)
	}
	in.reportingCurrency = hh.ReportingCurrency
	in.multiCurrency = hh.MultiCurrencyEnabled

	rates, err := r.q.ListFxRatesForReport(ctx, hid)
	if err != nil {
		return in, fmt.Errorf("list fx rates for report: %w", err)
	}
	for _, fr := range rates {
		in.fxRates = append(in.fxRates, reportFxRate{currency: fr.Currency, yearMonth: fr.YearMonth.Time, rate: fr.Rate.Decimal})
	}
	return in, nil
}
