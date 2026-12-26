package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
)

// Undo (ADR-0058 §2). A single-item soft delete is undone by clearing
// `deleted_at` on that one row; a snapshot replace is undone by archiving the
// replacement and restoring the original in one transaction. Every restore
// moves `updated_at`, which is what the report staleness watermark reads, so
// the affected months regenerate on the next read exactly as after a delete.
//
// The live partial unique indexes decide whether the slot is still free: a
// restore into a slot something else filled raises unique_violation, mapped to
// ErrUndoSlotTaken with nothing changed. A restore never reaches across
// households or under a deleted parent — both read as ErrNotFound, like every
// other id that is not the caller's to touch.

// undoRows folds a restore's (rows, err) into the repo's error vocabulary.
func undoRows(op string, rows int64, err error) error {
	if err != nil {
		if dberr.IsUnique(err) {
			return ErrUndoSlotTaken
		}
		return fmt.Errorf("%s: %w", op, err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// ----- single-row restores ------------------------------------------------

func (r *AssetRepo) UndoDeleteAssetSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreAssetSnapshot(ctx, db.RestoreAssetSnapshotParams{ID: snapshotID, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore asset snapshot", rows, err)
}

func (r *LiabilityRepo) UndoDeleteLiabilitySnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreLiabilitySnapshot(ctx, db.RestoreLiabilitySnapshotParams{ID: snapshotID, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore liability snapshot", rows, err)
}

func (r *ReceivableRepo) UndoDeleteReceivableSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreReceivableSnapshot(ctx, db.RestoreReceivableSnapshotParams{ID: snapshotID, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore receivable snapshot", rows, err)
}

func (r *InvestmentRepo) UndoDeleteInvestmentSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	// The restore and the term-window re-check share one transaction, so a refused
	// month leaves nothing restored (#1002).
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return fmt.Errorf("undo delete investment snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	snap, err := qtx.GetInvestmentSnapshotAnyState(ctx, db.GetInvestmentSnapshotAnyStateParams{ID: snapshotID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo delete investment snapshot: load: %w", err)
	}
	rows, err := qtx.RestoreInvestmentSnapshot(ctx, db.RestoreInvestmentSnapshotParams{ID: snapshotID, HouseholdID: hid, UpdatedBy: &user, Now: tx.Now})
	if err := undoRows("restore investment snapshot", rows, err); err != nil {
		return err
	}
	if err := checkRestoredSnapshotMonths(ctx, qtx, snap.InvestmentID, hid, snap.YearMonth.Time); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("undo delete investment snapshot: commit: %w", err)
	}
	return nil
}

func (r *InvestmentRepo) UndoDeleteInvestmentTransaction(ctx context.Context, transactionID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return fmt.Errorf("undo delete investment transaction: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	rows, err := qtx.RestoreInvestmentTransaction(ctx, db.RestoreInvestmentTransactionParams{ID: transactionID, HouseholdID: hid, UpdatedBy: &user, Now: tx.Now})
	if err := undoRows("restore investment transaction", rows, err); err != nil {
		return err
	}
	if err := checkRestoredTransaction(ctx, qtx, transactionID, hid); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("undo delete investment transaction: commit: %w", err)
	}
	return nil
}

// ----- term window on restore (#1002) ---------------------------------------
//
// A bond's or time deposit's term window is enforced on every forward write
// (INV-BONDS-03, INV-BONDS-05), but a restore brings a row back as it was, so the
// window can have moved since it was archived: a Buy edited later, a maturity
// narrowed. Each investment restore therefore re-checks what it brought back,
// after the restore and inside the same transaction, so a refusal rolls the whole
// undo back (ErrOutsideBondTerm / ErrOutsideDepositTerm -> 400, nothing changed).
// Both checks are no-ops for every subtype without a window, and look only at the
// restored rows, so an unrelated legacy row outside the window never blocks an undo.

// checkRestoredSnapshotMonths holds the months a restore brought back to the
// position's window. The position is live: a restore under a deleted parent
// already read as ErrNotFound.
func checkRestoredSnapshotMonths(ctx context.Context, q *db.Queries, invID, hid uuid.UUID, months ...time.Time) error {
	inv, err := q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: invID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo: get investment for term check: %w", err)
	}
	bounds, err := positionBounds(ctx, q, inv)
	if err != nil {
		return err
	}
	for _, m := range months {
		if err := bounds.checkSnapshotMonth(m); err != nil {
			return err
		}
	}
	return nil
}

// checkRestoredTransaction holds a restored transaction to its position's window.
// The window is read after the restore, so a restored Buy that opens the bond's
// term is judged against the term it now defines: it must leave the term
// non-empty, a restored Buy dated after maturity is refused, and one that becomes
// the earliest Buy must not strand history (below).
func checkRestoredTransaction(ctx context.Context, q *db.Queries, transactionID, hid uuid.UUID) error {
	txn, err := q.GetInvestmentTransactionByID(ctx, db.GetInvestmentTransactionByIDParams{ID: transactionID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo: get restored transaction: %w", err)
	}
	inv, err := q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: txn.InvestmentID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo: get investment for term check: %w", err)
	}
	bounds, err := positionBounds(ctx, q, inv)
	if err != nil {
		return err
	}
	if err := bounds.checkBondOrder(); err != nil {
		return err
	}
	if err := bounds.checkTransactionDate(txn.TransactionDate.Time); err != nil {
		return err
	}
	if inv.Subtype != "bond" || txn.TransactionType != TxnTypeBuy {
		return nil
	}
	// A restored Buy that becomes the bond's earliest moves the start of its term
	// to the Buy, so history dated before it would be stranded outside the new
	// window: judge the whole live history, as the forward "add a first Buy later
	// than existing entries" rule does (#574). A Buy that leaves the start where it
	// was cannot strand anything, so a legacy row elsewhere never blocks it.
	ledger, err := bondLedger(ctx, q, inv.ID, hid)
	if err != nil {
		return err
	}
	for _, o := range ledger {
		if o.ID != txn.ID && o.TransactionType == TxnTypeBuy && !dayStart(o.TransactionDate.Time).After(dayStart(txn.TransactionDate.Time)) {
			return nil
		}
	}
	return checkBondHistory(ctx, q, inv.ID, hid, bounds.maturity, ledger)
}

func (r *IncomeRepo) UndoDeleteIncome(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreIncome(ctx, db.RestoreIncomeParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore income", rows, err)
}

func (r *FxRateRepo) UndoDeleteFxRate(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreFxRate(ctx, db.RestoreFxRateParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore fx rate", rows, err)
}

func (r *InflationRateRepo) UndoDeleteInflationRate(ctx context.Context, id uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.RestoreInflationRate(ctx, db.RestoreInflationRateParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: r.clock.Now()})
	return undoRows("restore inflation rate", rows, err)
}

// ----- position restores --------------------------------------------------

// A position delete cascades its tombstone to the children that were live at
// the time, stamping them with the parent's own `deleted_at` (one transaction,
// one clock reading). The undo restores exactly those children, matched on that shared
// timestamp, so a snapshot or transaction the user had deleted or replaced
// earlier stays archived. Children go first, while the parent is still deleted,
// and a miss on the parent (another household, wrong subtype, not deleted)
// rolls the whole thing back.

func (r *AssetRepo) undoDeleteAsset(ctx context.Context, id uuid.UUID, subtype string) error {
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

	if _, err := qtx.CascadeRestoreAssetSnapshots(ctx, db.CascadeRestoreAssetSnapshotsParams{
		AssetID: id, HouseholdID: hid, UpdatedBy: &user,
		Now: tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade restore asset snapshots: %w", err)
	}
	rows, err := qtx.RestoreAsset(ctx, db.RestoreAssetParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Subtype: subtype, Now: tx.Now})
	if err := undoRows("restore asset", rows, err); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore asset: %w", err)
	}
	return nil
}

func (r *AssetRepo) UndoDeleteBankAccount(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteAsset(ctx, id, "bank_account")
}

func (r *AssetRepo) UndoDeleteProperty(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteAsset(ctx, id, "property")
}

func (r *AssetRepo) UndoDeleteVehicle(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteAsset(ctx, id, "vehicle")
}

func (r *LiabilityRepo) UndoDeleteLiability(ctx context.Context, id uuid.UUID) error {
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

	if _, err := qtx.CascadeRestoreLiabilitySnapshots(ctx, db.CascadeRestoreLiabilitySnapshotsParams{
		LiabilityID: id, HouseholdID: hid, UpdatedBy: &user,
		Now: tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade restore liability snapshots: %w", err)
	}
	rows, err := qtx.RestoreLiability(ctx, db.RestoreLiabilityParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: tx.Now})
	if err := undoRows("restore liability", rows, err); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore liability: %w", err)
	}
	return nil
}

func (r *ReceivableRepo) UndoDeleteReceivable(ctx context.Context, id uuid.UUID) error {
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

	if _, err := qtx.CascadeRestoreReceivableSnapshots(ctx, db.CascadeRestoreReceivableSnapshotsParams{
		ReceivableID: id, HouseholdID: hid, UpdatedBy: &user,
		Now: tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade restore receivable snapshots: %w", err)
	}
	rows, err := qtx.RestoreReceivable(ctx, db.RestoreReceivableParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: tx.Now})
	if err := undoRows("restore receivable", rows, err); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore receivable: %w", err)
	}
	return nil
}

func (r *InvestmentRepo) undoDeleteInvestment(ctx context.Context, id uuid.UUID, subtype string) error {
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

	if _, err := qtx.CascadeRestoreInvestmentSnapshots(ctx, db.CascadeRestoreInvestmentSnapshotsParams{
		InvestmentID: id, HouseholdID: hid, UpdatedBy: &user,
		Now: tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade restore investment snapshots: %w", err)
	}
	if _, err := qtx.CascadeRestoreInvestmentTransactions(ctx, db.CascadeRestoreInvestmentTransactionsParams{
		InvestmentID: id, HouseholdID: hid, UpdatedBy: &user,
		Now: tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade restore investment transactions: %w", err)
	}
	rows, err := qtx.RestoreInvestment(ctx, db.RestoreInvestmentParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Subtype: subtype, Now: tx.Now})
	if err := undoRows("restore investment", rows, err); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore investment: %w", err)
	}
	return nil
}

func (r *InvestmentRepo) UndoDeleteStock(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteInvestment(ctx, id, "stock")
}

func (r *InvestmentRepo) UndoDeleteMutualFund(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteInvestment(ctx, id, "mutual_fund")
}

func (r *InvestmentRepo) UndoDeleteGold(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteInvestment(ctx, id, "gold")
}

func (r *InvestmentRepo) UndoDeleteBond(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteInvestment(ctx, id, "bond")
}

func (r *InvestmentRepo) UndoDeleteTimeDeposit(ctx context.Context, id uuid.UUID) error {
	return r.undoDeleteInvestment(ctx, id, "time_deposit")
}

// ----- undo a replace -----------------------------------------------------

// snapshotSlot is the (position, month) a snapshot occupies, plus the two
// timestamps that link the rows of one write.
//
// A write that replaces or moves a snapshot archives the old row
// (`deleted_at = $now`) and inserts the new one (`created_at = $now`) in one
// transaction, and both statements are given the one clock reading the unit of
// work took after it began (dbtx.Begin, ADR-0060 R2), so the row a write
// archived carries a `deleted_at` exactly equal to the `created_at` of the row
// that took its place. An undo uses that equality to prove the rows it is asked
// to swap really belong to one write: no stored link is needed (a
// `supersedes` column would be wrong for these, see ADR-0058 §1). Every path
// that archives and inserts does so in one transaction and hands both
// statements tx.Now; read the clock a second time and the guard refuses a
// genuine undo.
type snapshotSlot struct {
	position uuid.UUID
	month    time.Time
	created  dbtime.Instant
	deleted  dbtime.Instant
}

func newSnapshotSlot(position uuid.UUID, month time.Time, created, deleted dbtime.Instant) snapshotSlot {
	return snapshotSlot{position, month, created, deleted}
}

// archivedWith reports whether this row was archived by the same transaction
// that created the row born at `created`.
func (s snapshotSlot) archivedWith(created dbtime.Instant) bool {
	return s.deleted.Valid && created.Valid && s.deleted.Time.Equal(created.Time)
}

// snapshotUndoOps adapts one snapshot group's sqlc queries to the shared
// undo-replace flow; the four groups are parallel tables, like the rest of the
// package.
type snapshotUndoOps struct {
	slot    func(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (snapshotSlot, error)
	archive func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error)
	restore func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error)
	// checkMonths re-checks the months an undo brought back against the position's
	// term window (#1002). Nil for the groups that have none; only investments do.
	checkMonths func(ctx context.Context, q *db.Queries, position, hid uuid.UUID, months ...time.Time) error
}

// undoReplaceSnapshot archives replacementID and restores restoreID in one
// transaction. It refuses (ErrUndoReplacementChanged, nothing changed) unless
// the replacement is the live row for the restored row's own slot and the
// restored row is the one that very write archived (its `deleted_at` equals the
// replacement's `created_at`, see snapshotSlot): edited again, deleted, from
// another slot, or an older archived row of the slot all fail the same way. An id outside the
// caller's household is ErrNotFound.
func undoReplaceSnapshot(ctx context.Context, pool *sql.DB, clock dbtx.Clock, q *db.Queries, ops snapshotUndoOps, restoreID, replacementID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	ctx, tx, err := dbtx.Begin(ctx, pool, clock)
	if err != nil {
		return fmt.Errorf("undo replace: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := q.WithTx(tx.Tx)

	orig, err := ops.slot(ctx, qtx, restoreID, hid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo replace: load original: %w", err)
	}
	repl, err := ops.slot(ctx, qtx, replacementID, hid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("undo replace: load replacement: %w", err)
	}
	if restoreID == replacementID || orig.position != repl.position || !orig.month.Equal(repl.month) {
		return ErrUndoReplacementChanged
	}
	// The original must be the row this very replacement archived, not an older
	// archived row of the same slot.
	if !orig.archivedWith(repl.created) {
		return ErrUndoReplacementChanged
	}

	rows, err := ops.archive(ctx, qtx, replacementID, hid, user, tx.Now)
	if err != nil {
		return fmt.Errorf("undo replace: archive replacement: %w", err)
	}
	if rows == 0 {
		return ErrUndoReplacementChanged
	}
	rows, err = ops.restore(ctx, qtx, restoreID, hid, user, tx.Now)
	if err := undoRows("undo replace: restore original", rows, err); err != nil {
		return err
	}
	if ops.checkMonths != nil {
		if err := ops.checkMonths(ctx, qtx, orig.position, hid, orig.month); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("undo replace: commit: %w", err)
	}
	return nil
}

func assetSnapshotUndoOps() snapshotUndoOps {
	return snapshotUndoOps{
		slot: func(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (snapshotSlot, error) {
			s, err := q.GetAssetSnapshotAnyState(ctx, db.GetAssetSnapshotAnyStateParams{ID: id, HouseholdID: hid})
			return newSnapshotSlot(s.AssetID, s.YearMonth.Time, s.CreatedAt, s.DeletedAt), err
		},
		archive: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.SoftDeleteAssetSnapshot(ctx, db.SoftDeleteAssetSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
		restore: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.RestoreAssetSnapshot(ctx, db.RestoreAssetSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
	}
}

func liabilitySnapshotUndoOps() snapshotUndoOps {
	return snapshotUndoOps{
		slot: func(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (snapshotSlot, error) {
			s, err := q.GetLiabilitySnapshotAnyState(ctx, db.GetLiabilitySnapshotAnyStateParams{ID: id, HouseholdID: hid})
			return newSnapshotSlot(s.LiabilityID, s.YearMonth.Time, s.CreatedAt, s.DeletedAt), err
		},
		archive: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.SoftDeleteLiabilitySnapshot(ctx, db.SoftDeleteLiabilitySnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
		restore: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.RestoreLiabilitySnapshot(ctx, db.RestoreLiabilitySnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
	}
}

func receivableSnapshotUndoOps() snapshotUndoOps {
	return snapshotUndoOps{
		slot: func(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (snapshotSlot, error) {
			s, err := q.GetReceivableSnapshotAnyState(ctx, db.GetReceivableSnapshotAnyStateParams{ID: id, HouseholdID: hid})
			return newSnapshotSlot(s.ReceivableID, s.YearMonth.Time, s.CreatedAt, s.DeletedAt), err
		},
		archive: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.SoftDeleteReceivableSnapshot(ctx, db.SoftDeleteReceivableSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
		restore: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.RestoreReceivableSnapshot(ctx, db.RestoreReceivableSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
	}
}

func investmentSnapshotUndoOps() snapshotUndoOps {
	return snapshotUndoOps{
		slot: func(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (snapshotSlot, error) {
			s, err := q.GetInvestmentSnapshotAnyState(ctx, db.GetInvestmentSnapshotAnyStateParams{ID: id, HouseholdID: hid})
			return newSnapshotSlot(s.InvestmentID, s.YearMonth.Time, s.CreatedAt, s.DeletedAt), err
		},
		archive: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.SoftDeleteInvestmentSnapshot(ctx, db.SoftDeleteInvestmentSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
		restore: func(ctx context.Context, q *db.Queries, id, hid, user uuid.UUID, now dbtime.Instant) (int64, error) {
			return q.RestoreInvestmentSnapshot(ctx, db.RestoreInvestmentSnapshotParams{ID: id, HouseholdID: hid, UpdatedBy: &user, Now: now})
		},
		checkMonths: checkRestoredSnapshotMonths,
	}
}

func (r *AssetRepo) UndoReplaceAssetSnapshot(ctx context.Context, restoreID, replacementID uuid.UUID) error {
	return undoReplaceSnapshot(ctx, r.pool, r.clock, r.q, assetSnapshotUndoOps(), restoreID, replacementID)
}

func (r *LiabilityRepo) UndoReplaceLiabilitySnapshot(ctx context.Context, restoreID, replacementID uuid.UUID) error {
	return undoReplaceSnapshot(ctx, r.pool, r.clock, r.q, liabilitySnapshotUndoOps(), restoreID, replacementID)
}

func (r *ReceivableRepo) UndoReplaceReceivableSnapshot(ctx context.Context, restoreID, replacementID uuid.UUID) error {
	return undoReplaceSnapshot(ctx, r.pool, r.clock, r.q, receivableSnapshotUndoOps(), restoreID, replacementID)
}

func (r *InvestmentRepo) UndoReplaceInvestmentSnapshot(ctx context.Context, restoreID, replacementID uuid.UUID) error {
	return undoReplaceSnapshot(ctx, r.pool, r.clock, r.q, investmentSnapshotUndoOps(), restoreID, replacementID)
}

// ----- undo a move --------------------------------------------------------

// undoMoveSnapshot reverses a move (snapshot_move.go) in one transaction: the
// moved row is archived, the displaced target row (when the move replaced one)
// is restored in the target month, and the original is restored in its own
// month. The caller names all three rows, so the guard has the same shape as
// undo-replace's: it refuses (ErrUndoReplacementChanged, nothing changed) unless
// the moved row is still live and the rows are consistent (same Position; the
// displaced row shares the moved row's month; the original sits in a different
// month). A slot something else has filled since is ErrUndoSlotTaken. An id
// outside the caller's household is ErrNotFound.
func undoMoveSnapshot(ctx context.Context, pool *sql.DB, clock dbtx.Clock, q *db.Queries, ops snapshotUndoOps, restoreID, movedID uuid.UUID, displacedID *uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	ctx, tx, err := dbtx.Begin(ctx, pool, clock)
	if err != nil {
		return fmt.Errorf("undo move: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := q.WithTx(tx.Tx)

	load := func(id uuid.UUID, what string) (snapshotSlot, error) {
		s, err := ops.slot(ctx, qtx, id, hid)
		if errors.Is(err, sql.ErrNoRows) {
			return snapshotSlot{}, ErrNotFound
		}
		if err != nil {
			return snapshotSlot{}, fmt.Errorf("undo move: load %s: %w", what, err)
		}
		return s, nil
	}
	orig, err := load(restoreID, "original")
	if err != nil {
		return err
	}
	moved, err := load(movedID, "moved row")
	if err != nil {
		return err
	}
	if restoreID == movedID || orig.position != moved.position || orig.month.Equal(moved.month) {
		return ErrUndoReplacementChanged
	}
	// Both rows the undo brings back must be the ones this very move archived.
	if !orig.archivedWith(moved.created) {
		return ErrUndoReplacementChanged
	}
	if displacedID != nil {
		disp, err := load(*displacedID, "displaced row")
		if err != nil {
			return err
		}
		if *displacedID == movedID || *displacedID == restoreID ||
			disp.position != moved.position || !disp.month.Equal(moved.month) ||
			!disp.archivedWith(moved.created) {
			return ErrUndoReplacementChanged
		}
	}

	rows, err := ops.archive(ctx, qtx, movedID, hid, user, tx.Now)
	if err != nil {
		return fmt.Errorf("undo move: archive moved row: %w", err)
	}
	if rows == 0 {
		return ErrUndoReplacementChanged
	}
	if displacedID != nil {
		rows, err = ops.restore(ctx, qtx, *displacedID, hid, user, tx.Now)
		if err := undoRows("undo move: restore displaced row", rows, err); err != nil {
			return err
		}
	}
	rows, err = ops.restore(ctx, qtx, restoreID, hid, user, tx.Now)
	if err := undoRows("undo move: restore original", rows, err); err != nil {
		return err
	}
	// The original's month is the one the move left; the displaced row (if any)
	// sits in the moved row's month, which the moved row already held inside the
	// window at the time of the move. Both are re-checked: the window may have
	// narrowed since (#1002).
	if ops.checkMonths != nil {
		months := []time.Time{orig.month}
		if displacedID != nil {
			months = append(months, moved.month)
		}
		if err := ops.checkMonths(ctx, qtx, orig.position, hid, months...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("undo move: commit: %w", err)
	}
	return nil
}

func (r *AssetRepo) UndoMoveAssetSnapshot(ctx context.Context, restoreID, movedID uuid.UUID, displacedID *uuid.UUID) error {
	return undoMoveSnapshot(ctx, r.pool, r.clock, r.q, assetSnapshotUndoOps(), restoreID, movedID, displacedID)
}

func (r *LiabilityRepo) UndoMoveLiabilitySnapshot(ctx context.Context, restoreID, movedID uuid.UUID, displacedID *uuid.UUID) error {
	return undoMoveSnapshot(ctx, r.pool, r.clock, r.q, liabilitySnapshotUndoOps(), restoreID, movedID, displacedID)
}

func (r *ReceivableRepo) UndoMoveReceivableSnapshot(ctx context.Context, restoreID, movedID uuid.UUID, displacedID *uuid.UUID) error {
	return undoMoveSnapshot(ctx, r.pool, r.clock, r.q, receivableSnapshotUndoOps(), restoreID, movedID, displacedID)
}

func (r *InvestmentRepo) UndoMoveInvestmentSnapshot(ctx context.Context, restoreID, movedID uuid.UUID, displacedID *uuid.UUID) error {
	return undoMoveSnapshot(ctx, r.pool, r.clock, r.q, investmentSnapshotUndoOps(), restoreID, movedID, displacedID)
}
