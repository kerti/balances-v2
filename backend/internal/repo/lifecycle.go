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
)

// Position lifecycle (ADR-0009). Each group defines its own status enum; the
// DB CHECK on each core table enforces the same value set, and migration 00012
// enforces the status/terminated_at biconditional. The sets below let the repo
// reject an unknown status with a clean 400 before it reaches the DB (where a
// constraint violation would otherwise surface as a 500).
const (
	StatusActive = "active"
	// StatusMatured is the terminal status a Maturity transaction flips a Bond
	// or TimeDeposit to (ADR-0009). Named because the flip is automatic in
	// CreateInvestmentTransaction, not user-supplied.
	StatusMatured = "matured"
	// StatusSold is the Investment terminal status settled by a Sell rather than
	// a Maturity — the other half of settlementTypeFor's matrix (ADR-0052 §6).
	StatusSold = "sold"
	// StatusUntracked says the Position left the Household's books rather than
	// being sold, paid off, collected or lost — the exit side of a Tracking
	// Change (ADR-0053 §3). It is the one terminal status every group defines,
	// Investment included: ADR-0053 §5 amends ADR-0052 §5 here, because a
	// departing member's portfolio did not lose its value, and booking it as a
	// large negative Investment Return is the falsehood #576 complained about.
	StatusUntracked = "untracked"
)

var (
	assetStatuses      = []string{StatusActive, "closed", "sold", "disposed", StatusUntracked}
	liabilityStatuses  = []string{StatusActive, "paid_off", "forgiven", "written_off", StatusUntracked}
	receivableStatuses = []string{StatusActive, "collected", "written_off", StatusUntracked}
	investmentStatuses = []string{StatusActive, "sold", "matured", StatusUntracked}
)

// LifecycleParams is the group-agnostic input for a lifecycle mutation. The
// terminate action is the same shape across all four groups; only the set of
// valid status values differs.
type LifecycleParams struct {
	Status          string
	TerminatedAt    *time.Time
	TerminationNote *string
}

// validatePositionLifecycle enforces, for any group: (a) status is one the
// group defines, and (b) the status/terminated_at biconditional — active means
// no termination date, any terminal status means a date is present. Returns
// ErrInvalidLifecycle (→ 400) on any violation.
func validatePositionLifecycle(allowed []string, p LifecycleParams) error {
	known := false
	for _, s := range allowed {
		if s == p.Status {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("%w: unknown status %q", ErrInvalidLifecycle, p.Status)
	}
	if p.Status == StatusActive && p.TerminatedAt != nil {
		return fmt.Errorf("%w: active position must not carry a termination date", ErrInvalidLifecycle)
	}
	if p.Status != StatusActive && p.TerminatedAt == nil {
		return fmt.Errorf("%w: %s position requires a termination date", ErrInvalidLifecycle, p.Status)
	}
	return nil
}

// assetTerminalStatuses narrows the group-level asset enum per subtype: a bank
// account cannot be "sold" or "disposed", a property or vehicle cannot be
// "closed". `untracked` is allowed for every subtype (ADR-0053 §5). Subtypes
// absent from the map are unconstrained beyond the group enum.
var assetTerminalStatuses = map[string][]string{
	"bank_account": {"closed", StatusUntracked},
	"property":     {"sold", "disposed", StatusUntracked},
	"vehicle":      {"sold", "disposed", StatusUntracked},
}

// validateAssetSubtypeStatus rejects a terminal status the asset's subtype does
// not offer (ErrInvalidLifecycle -> 400). Reactivation (active) is always fine.
func validateAssetSubtypeStatus(subtype, status string) error {
	if status == StatusActive {
		return nil
	}
	allowed, ok := assetTerminalStatuses[subtype]
	if !ok {
		return nil
	}
	for _, s := range allowed {
		if s == status {
			return nil
		}
	}
	return fmt.Errorf("%w: status %q is not valid for a %s", ErrInvalidLifecycle, status, subtype)
}

func (r *AssetRepo) UpdateAssetLifecycle(ctx context.Context, id uuid.UUID, p LifecycleParams) (*db.Asset, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePositionLifecycle(assetStatuses, p); err != nil {
		return nil, err
	}

	// Pre-read for the native currency the close snapshot is denominated in and
	// the prior terminated_at (the month whose close snapshot an un-terminate
	// reverses).
	asset, err := r.q.GetAssetByID(ctx, db.GetAssetByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get asset for lifecycle: %w", err)
	}
	// Re-saving the status the asset already has (a note or date edit) is
	// allowed even if the narrowing no longer offers it: a row recorded before
	// #827, or written by import/restore, must stay editable.
	if p.Status != asset.Status {
		if err := validateAssetSubtypeStatus(asset.Subtype, p.Status); err != nil {
			return nil, err
		}
	}
	priorTerminatedAt := asset.TerminatedAt

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	row, err := qtx.UpdateAssetLifecycle(ctx, db.UpdateAssetLifecycleParams{
		ID:              id,
		HouseholdID:     hid,
		Status:          p.Status,
		TerminatedAt:    dbtime.DatePtr(p.TerminatedAt),
		TerminationNote: p.TerminationNote,
		UpdatedBy:       &user,
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update asset lifecycle: %w", err)
	}

	ops := assetCloseSnapshotOps(qtx, id, asset.NativeCurrency, user, hid, tx.Now)
	if err := applyCloseSnapshot(ctx, ops, p, dbtime.TimePtr(priorTerminatedAt)); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}
	return &row, nil
}

func (r *LiabilityRepo) UpdateLiabilityLifecycle(ctx context.Context, id uuid.UUID, p LifecycleParams) (*db.Liability, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePositionLifecycle(liabilityStatuses, p); err != nil {
		return nil, err
	}

	liability, err := r.q.GetLiabilityByID(ctx, db.GetLiabilityByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get liability for lifecycle: %w", err)
	}
	priorTerminatedAt := liability.TerminatedAt

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	row, err := qtx.UpdateLiabilityLifecycle(ctx, db.UpdateLiabilityLifecycleParams{
		ID:              id,
		HouseholdID:     hid,
		Status:          p.Status,
		TerminatedAt:    dbtime.DatePtr(p.TerminatedAt),
		TerminationNote: p.TerminationNote,
		UpdatedBy:       &user,
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update liability lifecycle: %w", err)
	}

	ops := liabilityCloseSnapshotOps(qtx, id, liability.NativeCurrency, user, hid, tx.Now)
	if err := applyCloseSnapshot(ctx, ops, p, dbtime.TimePtr(priorTerminatedAt)); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}
	return &row, nil
}

func (r *ReceivableRepo) UpdateReceivableLifecycle(ctx context.Context, id uuid.UUID, p LifecycleParams) (*db.Receivable, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePositionLifecycle(receivableStatuses, p); err != nil {
		return nil, err
	}

	receivable, err := r.q.GetReceivableByID(ctx, db.GetReceivableByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get receivable for lifecycle: %w", err)
	}
	priorTerminatedAt := receivable.TerminatedAt

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	row, err := qtx.UpdateReceivableLifecycle(ctx, db.UpdateReceivableLifecycleParams{
		ID:              id,
		HouseholdID:     hid,
		Status:          p.Status,
		TerminatedAt:    dbtime.DatePtr(p.TerminatedAt),
		TerminationNote: p.TerminationNote,
		UpdatedBy:       &user,
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update receivable lifecycle: %w", err)
	}

	ops := receivableCloseSnapshotOps(qtx, id, receivable.NativeCurrency, user, hid, tx.Now)
	if err := applyCloseSnapshot(ctx, ops, p, dbtime.TimePtr(priorTerminatedAt)); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}
	return &row, nil
}

// UpdateInvestmentLifecycle terminates or reactivates an investment. Investment
// was the first group to write close-snapshot data on a lifecycle flip, because
// it is the only group with cash-flow transactions feeding the derived return
// (ADR-0008): without a truthful 0 close snapshot the return formula (Δvalue +
// cash_out − cash_in) double-counts the payout, the bug #17 introduced for
// Maturity and #25 removed at its source. ADR-0052 generalised the rule to all
// four groups — a position that left the portfolio during month M holds nothing
// at month-end whatever group it belongs to — so the branching below now lives
// in applyCloseSnapshot and the only investment-specific part left is the
// subtype-shaped 0 row.
//
// settle is the ADR-0052 §6 capture-at-source payload and is Investment-only:
// when non-nil it writes the terminal Sell/Maturity Transaction in this same
// database transaction, so the flip and the record of where the value went can
// never half-apply. nil leaves the ledger untouched — the raw-API and
// restore/import shape, which is exactly what the §7 advisory exists to surface.
func (r *InvestmentRepo) UpdateInvestmentLifecycle(ctx context.Context, id uuid.UUID, p LifecycleParams, settle *InvestmentSettlement) (*db.Investment, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePositionLifecycle(investmentStatuses, p); err != nil {
		return nil, err
	}

	// Pre-read for the subtype (close-snapshot shape) and the prior
	// terminated_at (the month whose close snapshot an un-terminate clears).
	inv, err := r.q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get investment for lifecycle: %w", err)
	}
	priorTerminatedAt := inv.TerminatedAt

	// A terminal status must be one this subtype's transaction matrix can settle
	// (ADR-0052 §6) — no matured Stock, no sold TimeDeposit. The group-level enum
	// above cannot see the subtype, so the check lands here, after the pre-read.
	//
	// Only a *transition into* an unsupported pair is refused. A position already
	// sitting on one — introduced by a restore, an import, or a raw call predating
	// this rule — stays fully editable, so its date and note can still be
	// corrected; the way out is to reactivate it and terminate it again properly,
	// which this never blocks because `active` is not a terminal status.
	//
	// `untracked` is exempt (ADR-0053 §5): the Investment left the books, nothing
	// was sold, and there is no Transaction that could settle it — demanding one
	// would make the status unreachable for every subtype.
	if p.Status != StatusActive && p.Status != StatusUntracked && p.Status != inv.Status {
		if _, err := settlementTypeFor(inv.Subtype, p.Status); err != nil {
			return nil, err
		}
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	// A bond's or time deposit's termination month is where the close snapshot
	// lands, so it must lie inside the term window like any other snapshot
	// (INV-BONDS-03, INV-BONDS-05, #1002). Checked before anything is written; a
	// bond with no live Buy has only the maturity bound. No-op for other subtypes
	// and for reactivation.
	if p.Status != StatusActive && p.TerminatedAt != nil {
		bounds, err := positionBounds(ctx, qtx, inv)
		if err != nil {
			return nil, err
		}
		if err := bounds.checkSnapshotMonth(*p.TerminatedAt); err != nil {
			return nil, err
		}
		// The settlement Sell/Maturity lands on the termination day through the raw
		// insert, not the forward create path, so it is held to the window to the
		// day here: the month check above lets a day before the earliest Buy in the
		// same month through. Without a settlement no transaction is written.
		if settle != nil {
			if err := bounds.checkTransactionDate(*p.TerminatedAt); err != nil {
				return nil, err
			}
		}
	}

	row, err := qtx.UpdateInvestmentLifecycle(ctx, db.UpdateInvestmentLifecycleParams{
		ID:              id,
		HouseholdID:     hid,
		Status:          p.Status,
		TerminatedAt:    dbtime.DatePtr(p.TerminatedAt),
		TerminationNote: p.TerminationNote,
		UpdatedBy:       &user,
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update investment lifecycle: %w", err)
	}

	// The settlement lands before the close snapshot so a failure in either half
	// rolls the other back together with the flip (ADR-0052 §6).
	if settle != nil {
		if err := writeSettlement(ctx, qtx, inv, p, *settle, user, hid, tx.Now); err != nil {
			return nil, err
		}
	}

	ops := investmentCloseSnapshotOps(qtx, id, inv.Subtype, inv.NativeCurrency, user, hid, tx.Now)
	if err := applyCloseSnapshot(ctx, ops, p, dbtime.TimePtr(priorTerminatedAt)); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}
	return &row, nil
}

// closeSnapshotRow is the group-agnostic slice of a snapshot row the
// close-snapshot machinery reads. On a close row, supersedes names the snapshot
// that close row displaced — the declared link un-terminate follows back
// (ADR-0052 §2, issue #602). It is nil on every row a user wrote, and on a close
// row that displaced nothing.
type closeSnapshotRow struct {
	id         uuid.UUID
	amount     decimal.Decimal
	supersedes *uuid.UUID
}

// closeSnapshotOps binds one group's five snapshot statements so the
// terminate/un-terminate logic below can be written once for all four
// (ADR-0052 §1). liveAt returns sql.ErrNoRows when the month holds no live
// snapshot; every other method treats "no row touched" as an error, because each
// is only ever called on a row just read inside the same transaction.
type closeSnapshotOps struct {
	liveAt      func(ctx context.Context, month time.Time) (closeSnapshotRow, error)
	archive     func(ctx context.Context, id uuid.UUID) error
	restore     func(ctx context.Context, id uuid.UUID) error
	insertZero  func(ctx context.Context, month time.Time, asOf time.Time, supersedes *uuid.UUID) error
	refreshZero func(ctx context.Context, id uuid.UUID, asOf time.Time) error
}

// applyCloseSnapshot is the whole of ADR-0052 §1–2: a terminal flip writes a
// truthful 0-value close snapshot at the termination month, and the
// un-terminate correction (ADR-0009's correction affordance) puts back what was
// there. Neither branch fires when the flip changes nothing about termination —
// an active→active edit, or a status change between two terminal values that
// keeps the same month, still re-asserts the close row, which is idempotent in
// effect if not in rows.
func applyCloseSnapshot(ctx context.Context, ops closeSnapshotOps, p LifecycleParams, priorTerminatedAt *time.Time) error {
	switch {
	case p.Status != StatusActive && p.TerminatedAt != nil:
		return writeCloseSnapshot(ctx, ops, *p.TerminatedAt)
	case p.Status == StatusActive && priorTerminatedAt != nil:
		return revertCloseSnapshot(ctx, ops, *priorTerminatedAt)
	}
	return nil
}

// writeCloseSnapshot displaces whatever the user recorded at the termination
// month and inserts the 0-value close row in its place. Displacement is
// soft-delete + insert rather than #25's in-place overwrite (ADR-0052 §2): the
// partial unique index is `(position_id, year_month) WHERE deleted_at IS NULL`,
// so the archived row survives alongside the close row and un-terminate can
// hand it back. The close row records which row that was in `supersedes`; the
// index is also why the link runs in that direction, since the archive has to
// happen before the insert.
func writeCloseSnapshot(ctx context.Context, ops closeSnapshotOps, terminatedAt time.Time) error {
	month := monthStart(terminatedAt)
	var displaced *uuid.UUID
	live, err := ops.liveAt(ctx, month)
	switch {
	case err == nil:
		if live.amount.IsZero() {
			// The month already holds a close row — a re-asserted terminal flip,
			// or a maturity-date edit that stayed inside the month. Refresh it in
			// place rather than displacing it: that keeps its `supersedes`, the
			// handle on the row it originally displaced, and stops repeated flips
			// piling up tombstones.
			return ops.refreshZero(ctx, live.id, terminatedAt)
		}
		if err := ops.archive(ctx, live.id); err != nil {
			return err
		}
		displaced = &live.id
	case errors.Is(err, sql.ErrNoRows):
		// No snapshot recorded that month — nothing to displace.
	default:
		return err
	}
	return ops.insertZero(ctx, month, terminatedAt, displaced)
}

// revertCloseSnapshot is writeCloseSnapshot's inverse. It only ever removes a
// zero-amount row: a non-zero live snapshot at the termination month is one the
// user recorded while the position was terminated (snapshots, unlike
// transactions, are not blocked on a terminated position), and theirs wins over
// anything we archived. With the close row gone the month is free, so the row it
// displaced is restored — leaving the reactivated position carrying its own
// recorded value, not 0 and not a hole (INV-LIFECYCLE-04).
//
// The row to restore is whatever the close row's `supersedes` names. A nil one
// means the close row displaced nothing, so the month is correctly left empty
// and the carry-forward rule takes over.
func revertCloseSnapshot(ctx context.Context, ops closeSnapshotOps, priorTerminatedAt time.Time) error {
	month := monthStart(priorTerminatedAt)
	live, err := ops.liveAt(ctx, month)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if !live.amount.IsZero() {
		return nil
	}
	if err := ops.archive(ctx, live.id); err != nil {
		return err
	}
	if live.supersedes == nil {
		return nil
	}
	return ops.restore(ctx, *live.supersedes)
}

func assetCloseSnapshotOps(qtx *db.Queries, id uuid.UUID, currency string, user, hid uuid.UUID, now dbtime.Instant) closeSnapshotOps {
	return closeSnapshotOps{
		liveAt: func(ctx context.Context, month time.Time) (closeSnapshotRow, error) {
			s, err := qtx.GetAssetSnapshotAtMonth(ctx, db.GetAssetSnapshotAtMonthParams{
				AssetID: id, YearMonth: dbtime.NewDate(month), HouseholdID: hid,
			})
			if err != nil {
				return closeSnapshotRow{}, err
			}
			return closeSnapshotRow{id: s.ID, amount: s.Amount.Decimal, supersedes: s.Supersedes}, nil
		},
		archive: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.SoftDeleteAssetSnapshot(ctx, db.SoftDeleteAssetSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("archive asset snapshot", n, err)
		},
		restore: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.RestoreAssetSnapshot(ctx, db.RestoreAssetSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("restore asset snapshot", n, err)
		},
		insertZero: func(ctx context.Context, month time.Time, asOf time.Time, supersedes *uuid.UUID) error {
			if _, err := qtx.CreateAssetSnapshot(ctx, db.CreateAssetSnapshotParams{
				ID:          id,
				YearMonth:   dbtime.NewDate(month),
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				CreatedBy:   &user,
				HouseholdID: hid,
				Supersedes:  supersedes,
				NewID:       uuid.New(),
				Now:         now,
			}); err != nil {
				return fmt.Errorf("close snapshot on termination: %w", err)
			}
			return nil
		},
		refreshZero: func(ctx context.Context, snapID uuid.UUID, asOf time.Time) error {
			if _, err := qtx.UpdateAssetSnapshot(ctx, db.UpdateAssetSnapshotParams{
				ID:          snapID,
				HouseholdID: hid,
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				UpdatedBy:   &user,
				Now:         now,
			}); err != nil {
				return fmt.Errorf("refresh close snapshot: %w", err)
			}
			return nil
		},
	}
}

func liabilityCloseSnapshotOps(qtx *db.Queries, id uuid.UUID, currency string, user, hid uuid.UUID, now dbtime.Instant) closeSnapshotOps {
	return closeSnapshotOps{
		liveAt: func(ctx context.Context, month time.Time) (closeSnapshotRow, error) {
			s, err := qtx.GetLiabilitySnapshotAtMonth(ctx, db.GetLiabilitySnapshotAtMonthParams{
				LiabilityID: id, YearMonth: dbtime.NewDate(month), HouseholdID: hid,
			})
			if err != nil {
				return closeSnapshotRow{}, err
			}
			return closeSnapshotRow{id: s.ID, amount: s.Amount.Decimal, supersedes: s.Supersedes}, nil
		},
		archive: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.SoftDeleteLiabilitySnapshot(ctx, db.SoftDeleteLiabilitySnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("archive liability snapshot", n, err)
		},
		restore: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.RestoreLiabilitySnapshot(ctx, db.RestoreLiabilitySnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("restore liability snapshot", n, err)
		},
		insertZero: func(ctx context.Context, month time.Time, asOf time.Time, supersedes *uuid.UUID) error {
			if _, err := qtx.CreateLiabilitySnapshot(ctx, db.CreateLiabilitySnapshotParams{
				ID:          id,
				YearMonth:   dbtime.NewDate(month),
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				CreatedBy:   &user,
				HouseholdID: hid,
				Supersedes:  supersedes,
				NewID:       uuid.New(),
				Now:         now,
			}); err != nil {
				return fmt.Errorf("close snapshot on termination: %w", err)
			}
			return nil
		},
		refreshZero: func(ctx context.Context, snapID uuid.UUID, asOf time.Time) error {
			if _, err := qtx.UpdateLiabilitySnapshot(ctx, db.UpdateLiabilitySnapshotParams{
				ID:          snapID,
				HouseholdID: hid,
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				UpdatedBy:   &user,
				Now:         now,
			}); err != nil {
				return fmt.Errorf("refresh close snapshot: %w", err)
			}
			return nil
		},
	}
}

func receivableCloseSnapshotOps(qtx *db.Queries, id uuid.UUID, currency string, user, hid uuid.UUID, now dbtime.Instant) closeSnapshotOps {
	return closeSnapshotOps{
		liveAt: func(ctx context.Context, month time.Time) (closeSnapshotRow, error) {
			s, err := qtx.GetReceivableSnapshotAtMonth(ctx, db.GetReceivableSnapshotAtMonthParams{
				ReceivableID: id, YearMonth: dbtime.NewDate(month), HouseholdID: hid,
			})
			if err != nil {
				return closeSnapshotRow{}, err
			}
			return closeSnapshotRow{id: s.ID, amount: s.Amount.Decimal, supersedes: s.Supersedes}, nil
		},
		archive: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.SoftDeleteReceivableSnapshot(ctx, db.SoftDeleteReceivableSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("archive receivable snapshot", n, err)
		},
		restore: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.RestoreReceivableSnapshot(ctx, db.RestoreReceivableSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("restore receivable snapshot", n, err)
		},
		insertZero: func(ctx context.Context, month time.Time, asOf time.Time, supersedes *uuid.UUID) error {
			if _, err := qtx.CreateReceivableSnapshot(ctx, db.CreateReceivableSnapshotParams{
				ID:          id,
				YearMonth:   dbtime.NewDate(month),
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				CreatedBy:   &user,
				HouseholdID: hid,
				Supersedes:  supersedes,
				NewID:       uuid.New(),
				Now:         now,
			}); err != nil {
				return fmt.Errorf("close snapshot on termination: %w", err)
			}
			return nil
		},
		refreshZero: func(ctx context.Context, snapID uuid.UUID, asOf time.Time) error {
			if _, err := qtx.UpdateReceivableSnapshot(ctx, db.UpdateReceivableSnapshotParams{
				ID:          snapID,
				HouseholdID: hid,
				Amount:      scaled.N4(decimal.Zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				UpdatedBy:   &user,
				Now:         now,
			}); err != nil {
				return fmt.Errorf("refresh close snapshot: %w", err)
			}
			return nil
		},
	}
}

// investmentCloseSnapshotOps differs from the other three only in insertZero:
// the investment_snapshot_shape CHECK demands quantity/price_per_unit for
// stock/mutual_fund/gold and accrued_interest for bond/time_deposit, all 0 here.
func investmentCloseSnapshotOps(qtx *db.Queries, id uuid.UUID, subtype, currency string, user, hid uuid.UUID, now dbtime.Instant) closeSnapshotOps {
	return closeSnapshotOps{
		liveAt: func(ctx context.Context, month time.Time) (closeSnapshotRow, error) {
			s, err := qtx.GetInvestmentSnapshotAtMonth(ctx, db.GetInvestmentSnapshotAtMonthParams{
				InvestmentID: id, YearMonth: dbtime.NewDate(month), HouseholdID: hid,
			})
			if err != nil {
				return closeSnapshotRow{}, err
			}
			return closeSnapshotRow{id: s.ID, amount: s.Amount.Decimal, supersedes: s.Supersedes}, nil
		},
		archive: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.SoftDeleteInvestmentSnapshot(ctx, db.SoftDeleteInvestmentSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("archive investment snapshot", n, err)
		},
		restore: func(ctx context.Context, snapID uuid.UUID) error {
			n, err := qtx.RestoreInvestmentSnapshot(ctx, db.RestoreInvestmentSnapshotParams{
				ID: snapID, HouseholdID: hid, UpdatedBy: &user,
				Now: now,
			})
			return closeSnapshotWriteErr("restore investment snapshot", n, err)
		},
		insertZero: func(ctx context.Context, month time.Time, asOf time.Time, supersedes *uuid.UUID) error {
			zero := decimal.Zero
			params := db.CreateInvestmentSnapshotParams{
				ID:          id,
				YearMonth:   dbtime.NewDate(month),
				Amount:      scaled.N4(zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				CreatedBy:   &user,
				HouseholdID: hid,
				Supersedes:  supersedes,
				NewID:       uuid.New(),
				Now:         now,
			}
			switch subtype {
			case "bond", "time_deposit":
				params.AccruedInterest = scaled.N4Ptr(&zero)
			default: // stock, mutual_fund, gold
				params.Quantity = scaled.N8Ptr(&zero)
				params.PricePerUnit = scaled.N4Ptr(&zero)
			}
			if _, err := qtx.CreateInvestmentSnapshot(ctx, params); err != nil {
				return fmt.Errorf("close snapshot on termination: %w", err)
			}
			return nil
		},
		refreshZero: func(ctx context.Context, snapID uuid.UUID, asOf time.Time) error {
			zero := decimal.Zero
			params := db.UpdateInvestmentSnapshotParams{
				ID:          snapID,
				HouseholdID: hid,
				Amount:      scaled.N4(zero),
				Currency:    currency,
				AsOfDate:    dbtime.DatePtr(&asOf),
				UpdatedBy:   &user,
				Now:         now,
			}
			switch subtype {
			case "bond", "time_deposit":
				params.AccruedInterest = scaled.N4Ptr(&zero)
			default: // stock, mutual_fund, gold
				params.Quantity = scaled.N8Ptr(&zero)
				params.PricePerUnit = scaled.N4Ptr(&zero)
			}
			if _, err := qtx.UpdateInvestmentSnapshot(ctx, params); err != nil {
				return fmt.Errorf("refresh close snapshot: %w", err)
			}
			return nil
		},
	}
}

// closeSnapshotWriteErr folds the :execrows contract of the archive/restore
// statements into one check. Both are called only on a row read in the same
// transaction, so RowsAffected == 0 means the row moved underneath us — an
// anomaly worth rolling the whole flip back for, not something to swallow.
func closeSnapshotWriteErr(what string, rows int64, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if rows == 0 {
		return fmt.Errorf("%s: no row affected", what)
	}
	return nil
}
