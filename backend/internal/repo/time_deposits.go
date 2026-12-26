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

// RolloverRef is the minimal pointer to a neighbour in a rollover chain — just
// enough to render a clickable link on the TD detail screen (issue #29).
type RolloverRef struct {
	ID          uuid.UUID `json:"id"`
	DisplayName string    `json:"display_name"`
}

// TimeDeposit is the aggregate returned by Get/Create — the core investment
// row joined with its time_deposit_details extension.
type TimeDeposit struct {
	Investment db.Investment        `json:"investment"`
	Details    db.TimeDepositDetail `json:"details"`
	// RolledFrom / RolledTo are the immediate rollover-chain neighbours, derived
	// (not stored): RolledFrom is the matured deposit this one redeployed (from
	// the stored rolled_from_investment_id); RolledTo is the live deposit rolled
	// over from this one. The detail screen renders both as links, and a non-nil
	// RolledTo suppresses the rollover callout (issue #29). Both nil on Create.
	RolledFrom *RolloverRef `json:"rolled_from"`
	RolledTo   *RolloverRef `json:"rolled_to"`
}

type TimeDepositListItem struct {
	Investment     db.Investment          `json:"investment"`
	Details        db.TimeDepositDetail   `json:"details"`
	LatestSnapshot *db.InvestmentSnapshot `json:"latest_snapshot"`
	// CostBasis is the principal directly — a TD ledger holds only the
	// terminal Maturity transaction, never buys (issue #18).
	CostBasis decimal.Decimal `json:"cost_basis"`
	// Ledger summary for the row (issue #67). A TD ledger holds at most the
	// terminal Maturity, so this is 0 or 1. LastTransactionDate is YYYY-MM-DD,
	// nil when there are none.
	TransactionCount    int     `json:"transaction_count"`
	LastTransactionDate *string `json:"last_transaction_date"`
}

type CreateTimeDepositParams struct {
	DisplayName     string
	Description     *string
	OwnershipType   string
	SoleOwnerUserID *uuid.UUID
	NativeCurrency  string
	RiskProfile     string
	BankName        string
	Principal       decimal.Decimal
	InterestRate    decimal.Decimal
	TermMonths      int32
	PlacementDate   time.Time
	MaturityDate    time.Time
	RolloverPolicy  string // "auto_renew_principal" | "auto_renew_with_interest" | "no_rollover"
	// RolledFromInvestmentID links this deposit back to the matured position
	// whose funds it redeploys (issue #29). Nil for a fresh deposit.
	RolledFromInvestmentID *uuid.UUID
	// EntryType declares what this Position's birth was — `acquired` (funded from
	// wealth already tracked here) or `newly_tracked` (already owned, or arrived
	// with the Household). Empty normalises to `acquired` (ADR-0053 §3).
	EntryType string
	// TagID, when set, tags the new Position in the same transaction (issue
	// #839). It must be a live Tag of the caller's household, else ErrNotFound.
	TagID *uuid.UUID
}

type UpdateTimeDepositParams struct {
	DisplayName     string
	Description     *string
	OwnershipType   string
	SoleOwnerUserID *uuid.UUID
	RiskProfile     string
	BankName        string
	Principal       decimal.Decimal
	InterestRate    decimal.Decimal
	TermMonths      int32
	PlacementDate   time.Time
	MaturityDate    time.Time
	RolloverPolicy  string
	// EntryType re-declares the Position's birth; nil leaves the existing
	// declaration alone. This control is the ONLY remedy for a mis-declared entry
	// — the engine cannot detect one — so it is deliberately editable after the
	// fact (ADR-0053 §3).
	EntryType *string
	// Tag re-tags the Position in the same transaction when Set: a uuid assigns,
	// null clears, absent leaves it alone (issue #839).
	Tag TagChange
}

// termBounds is a position's term window. For a time deposit it is
// [placement_date, maturity_date] — the span its principal is locked for; for a
// bond it is [earliest live Buy, maturity_date] (#574), where a bond with no Buy
// yet has a zero placement and so no lower bound. Every snapshot and
// transaction of the position must fall inside it (issue #62). The zero value
// is "unbounded" and makes every check a no-op, so the shared snapshot/
// transaction paths can call the checks unconditionally and have them apply
// only to time deposits and bonds.
type termBounds struct {
	placement time.Time
	maturity  time.Time
	// bond marks a bond's window: the checks answer ErrOutsideBondTerm instead of
	// ErrOutsideDepositTerm, and none of the time-deposit value derivation (a
	// deposit's accrued_interest = Value − principal) applies.
	bond bool
	// principal is the deposit's principal in force (#844). A time deposit has
	// one principal for its whole term — a rollover creates a successor row whose
	// principal is the rolled amount (ADR-0009) — so time_deposit_details.principal
	// is it. Only meaningful when !unbounded().
	principal decimal.Decimal
}

func (b termBounds) unbounded() bool { return b.placement.IsZero() && b.maturity.IsZero() }

// derivesAccrued reports whether the position is a time deposit, whose snapshots
// store accrued_interest = Value − principal (#844); a bond's window is not that.
func (b termBounds) derivesAccrued() bool { return !b.unbounded() && !b.bond }

// outside builds the typed rejection for this window's position kind.
func (b termBounds) outside(format string, args ...any) error {
	sentinel := ErrOutsideDepositTerm
	if b.bond {
		sentinel = ErrOutsideBondTerm
	}
	return fmt.Errorf("%w: "+format, append([]any{sentinel}, args...)...)
}

// window renders the window's ends for an error message; a bond with no Buy has
// no start.
func (b termBounds) window(layout string) string {
	start := "(no Buy)"
	if !b.placement.IsZero() {
		start = b.placement.Format(layout)
	}
	return start + ".." + b.maturity.Format(layout)
}

// timeDepositBounds loads the term window for a time deposit. Any other subtype
// returns unbounded bounds; bonds have their own window, derived from the ledger
// (bondBounds, #574) — positionBounds picks between them.
func timeDepositBounds(ctx context.Context, q *db.Queries, inv db.Investment) (termBounds, error) {
	if inv.Subtype != "time_deposit" {
		return termBounds{}, nil
	}
	d, err := q.GetTimeDepositDetailsByInvestmentID(ctx, inv.ID)
	if err != nil {
		return termBounds{}, fmt.Errorf("load time deposit bounds: %w", err)
	}
	return termBounds{placement: d.PlacementDate.Time, maturity: d.MaturityDate.Time, principal: d.Principal.Decimal}, nil
}

// accruedForSnapshot is the accrued_interest a snapshot of this investment is
// stored with. A time deposit's statement shows one net figure (the Value), so
// the server derives the interest as Value − principal in force and ignores any
// accrued_interest the client sent (#844); every other subtype stores what the
// client supplied. The derived figure is range-checked where it is made: Value
// and principal each fit 12 integer digits, but their difference needs 13 when
// the signs differ (ADR-0060 R1), so it is refused as ErrValueOutOfRange.
func (b termBounds) accruedForSnapshot(amount decimal.Decimal, supplied *decimal.Decimal) (*decimal.Decimal, error) {
	if !b.derivesAccrued() {
		return supplied, nil
	}
	derived, err := derivedAccrued(amount, b.principal)
	if err != nil {
		return nil, err
	}
	return &derived, nil
}

// derivedAccrued is Value − principal, checked against the Money range.
func derivedAccrued(amount, principal decimal.Decimal) (decimal.Decimal, error) {
	derived := amount.Sub(principal)
	if err := scaled.Money.Check(derived); err != nil {
		return decimal.Decimal{}, fmt.Errorf("derived accrued interest: %w", err)
	}
	return derived, nil
}

// accruedForImportedSnapshot is accruedForSnapshot for a workbook-import row
// (#883): a time deposit's accrued_interest is Value − principal in force, the
// file's accrued column ignored — except the close snapshot, the 0/0 reading a
// terminal flip wrote at the termination month (an export carries it, so a
// re-import must hand it back untouched). A zero Value at a terminated deposit's
// termination month is recognised the way isCloseRow does everywhere else.
func (b termBounds) accruedForImportedSnapshot(terminatedAt *time.Time, month time.Time, amount decimal.Decimal, supplied *decimal.Decimal) (*decimal.Decimal, error) {
	if b.derivesAccrued() && isCloseRow(terminatedAt, month, amount) {
		zero := decimal.Zero
		return &zero, nil
	}
	return b.accruedForSnapshot(amount, supplied)
}

// checkSnapshotMonth confines a snapshot to the term at month granularity: its
// year_month must lie within the placement month..maturity month, inclusive —
// a placement on the 20th still admits that whole month's reading (issue #62).
func (b termBounds) checkSnapshotMonth(yearMonth time.Time) error {
	if b.unbounded() {
		return nil
	}
	ym := monthStart(yearMonth)
	if (!b.placement.IsZero() && ym.Before(monthStart(b.placement))) || ym.After(monthStart(b.maturity)) {
		return b.outside("snapshot month %s is outside %s", yearMonth.Format("2006-01"), b.window("2006-01"))
	}
	return nil
}

// checkTransactionDate confines a transaction — for a time deposit only the
// terminal Maturity event — to the term to the day: placement_date <= date <=
// maturity_date (the hard upper bound, issue #62).
func (b termBounds) checkTransactionDate(date time.Time) error {
	if b.unbounded() {
		return nil
	}
	d := dayStart(date)
	if (!b.placement.IsZero() && d.Before(dayStart(b.placement))) || d.After(dayStart(b.maturity)) {
		return b.outside("transaction date %s is outside %s", date.Format("2006-01-02"), b.window("2006-01-02"))
	}
	return nil
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func dayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func (r *InvestmentRepo) CreateTimeDeposit(ctx context.Context, p CreateTimeDepositParams) (*TimeDeposit, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	// The term must be a non-empty forward window (issue #62). Caught here for a
	// clean 400; the DB CHECK (migration 00004) is the backstop.
	if !p.MaturityDate.After(p.PlacementDate) {
		return nil, ErrInvalidDepositTerm
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qtx := r.q.WithTx(tx.Tx)
	// Belt + suspenders: a rollover source must belong to this household, else a
	// crafted ID could flip another household's callout off (issue #29 / tenancy
	// convention). The FK guarantees existence; this guarantees ownership.
	if p.RolledFromInvestmentID != nil {
		if _, err := qtx.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{
			ID:          *p.RolledFromInvestmentID,
			HouseholdID: hid,
		}); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("verify rollover source: %w", err)
		}
	}
	inv, err := qtx.CreateInvestment(ctx, db.CreateInvestmentParams{
		HouseholdID:            hid,
		DisplayName:            p.DisplayName,
		Description:            p.Description,
		Subtype:                "time_deposit",
		OwnershipType:          p.OwnershipType,
		SoleOwnerUserID:        p.SoleOwnerUserID,
		NativeCurrency:         p.NativeCurrency,
		RiskProfile:            p.RiskProfile,
		RolledFromInvestmentID: p.RolledFromInvestmentID,
		CreatedBy:              &user,
		EntryType:              entryTypeOrDefault(p.EntryType),
		NewID:                  uuid.New(),
		Now:                    tx.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("create investment: %w", err)
	}

	details, err := qtx.CreateTimeDepositDetails(ctx, db.CreateTimeDepositDetailsParams{
		InvestmentID:   inv.ID,
		BankName:       p.BankName,
		Principal:      scaled.N4(p.Principal),
		InterestRate:   scaled.N8(p.InterestRate),
		TermMonths:     p.TermMonths,
		PlacementDate:  dbtime.NewDate(p.PlacementDate),
		MaturityDate:   dbtime.NewDate(p.MaturityDate),
		RolloverPolicy: p.RolloverPolicy,
	})
	if err != nil {
		return nil, fmt.Errorf("create time_deposit_details: %w", err)
	}

	if p.TagID != nil {
		if err := assignTag(ctx, qtx, hid, user, TagGroupInvestment, inv.ID, p.TagID, tx.Now); err != nil {
			return nil, err
		}
		inv.TagID = p.TagID
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return &TimeDeposit{Investment: inv, Details: details}, nil
}

func (r *InvestmentRepo) GetTimeDeposit(ctx context.Context, id uuid.UUID) (*TimeDeposit, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	inv, err := r.q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if inv.Subtype != "time_deposit" {
		return nil, ErrNotFound
	}

	details, err := r.q.GetTimeDepositDetailsByInvestmentID(ctx, inv.ID)
	if err != nil {
		return nil, fmt.Errorf("get time_deposit_details: %w", err)
	}

	td := &TimeDeposit{Investment: inv, Details: details}

	// The deposit this one redeployed (if any). Household-scoped Get also drops a
	// soft-deleted or cross-tenant source defensively — a dangling link just
	// renders no "rolled over from" line rather than erroring.
	if inv.RolledFromInvestmentID != nil {
		src, err := r.q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{
			ID:          *inv.RolledFromInvestmentID,
			HouseholdID: hid,
		})
		switch {
		case err == nil:
			td.RolledFrom = &RolloverRef{ID: src.ID, DisplayName: src.DisplayName}
		case errors.Is(err, sql.ErrNoRows):
			// dangling/cross-tenant source — leave RolledFrom nil
		default:
			return nil, fmt.Errorf("get rollover source: %w", err)
		}
	}

	// The live deposit rolled over from this one (if any).
	succ, err := r.q.GetRolloverSuccessor(ctx, db.GetRolloverSuccessorParams{
		RolledFromInvestmentID: &inv.ID,
		HouseholdID:            hid,
	})
	switch {
	case err == nil:
		td.RolledTo = &RolloverRef{ID: succ.ID, DisplayName: succ.DisplayName}
	case errors.Is(err, sql.ErrNoRows):
		// no successor — leave RolledTo nil
	default:
		return nil, fmt.Errorf("get rollover successor: %w", err)
	}

	return td, nil
}

func (r *InvestmentRepo) ListTimeDeposits(ctx context.Context) ([]TimeDepositListItem, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	subtype := "time_deposit"
	invs, err := r.q.ListInvestmentsByHousehold(ctx, db.ListInvestmentsByHouseholdParams{
		HouseholdID: hid,
		Subtype:     &subtype,
	})
	if err != nil {
		return nil, fmt.Errorf("list investments: %w", err)
	}
	if len(invs) == 0 {
		return []TimeDepositListItem{}, nil
	}

	ids := make([]uuid.UUID, len(invs))
	for i, x := range invs {
		ids[i] = x.ID
	}

	details, err := r.q.ListTimeDepositDetailsByInvestmentIDs(ctx, db.ListTimeDepositDetailsByInvestmentIDsParams{HouseholdID: hid, InvestmentIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list time_deposit_details: %w", err)
	}
	detailByID := make(map[uuid.UUID]db.TimeDepositDetail, len(details))
	for _, d := range details {
		detailByID[d.InvestmentID] = d
	}

	snapshots, err := r.q.ListLatestInvestmentSnapshotsByInvestmentIDs(ctx, db.ListLatestInvestmentSnapshotsByInvestmentIDsParams{HouseholdID: hid, InvestmentIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list latest investment snapshots: %w", err)
	}
	snapByID := make(map[uuid.UUID]db.InvestmentSnapshot, len(snapshots))
	for _, s := range snapshots {
		snapByID[s.InvestmentID] = s
	}

	txns, err := r.q.ListInvestmentTransactionsByInvestmentIDs(ctx, db.ListInvestmentTransactionsByInvestmentIDsParams{HouseholdID: hid, InvestmentIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list investment transactions: %w", err)
	}
	txnByID := groupTransactionsByInvestment(txns)

	out := make([]TimeDepositListItem, 0, len(invs))
	for _, x := range invs {
		count, lastDate := transactionAggregates(txnByID[x.ID])
		item := TimeDepositListItem{
			Investment:          x,
			Details:             detailByID[x.ID],
			CostBasis:           detailByID[x.ID].Principal.Decimal,
			TransactionCount:    count,
			LastTransactionDate: lastDate,
		}
		if s, ok := snapByID[x.ID]; ok {
			s := s
			item.LatestSnapshot = &s
		}
		out = append(out, item)
	}
	return out, nil
}

func (r *InvestmentRepo) UpdateTimeDeposit(ctx context.Context, id uuid.UUID, p UpdateTimeDepositParams) (*TimeDeposit, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if !p.MaturityDate.After(p.PlacementDate) {
		return nil, ErrInvalidDepositTerm
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qtx := r.q.WithTx(tx.Tx)
	inv, err := qtx.UpdateInvestment(ctx, db.UpdateInvestmentParams{
		ID:              id,
		HouseholdID:     hid,
		DisplayName:     p.DisplayName,
		Description:     p.Description,
		OwnershipType:   p.OwnershipType,
		SoleOwnerUserID: p.SoleOwnerUserID,
		RiskProfile:     p.RiskProfile,
		UpdatedBy:       &user,
		EntryType:       p.EntryType,
		Now:             tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update investment: %w", err)
	}
	if inv.Subtype != "time_deposit" {
		return nil, ErrNotFound
	}

	// Narrowing the term must not strand history outside the new window: a
	// snapshot whose month, or a transaction whose date, no longer fits is a
	// silent integrity hole. Reject the edit and let the user fix the offending
	// entry first (issue #62). Validated against the new bounds before the
	// details write so the whole update rolls back cleanly.
	newBounds := termBounds{placement: p.PlacementDate, maturity: p.MaturityDate}
	if err := r.revalidateHistoryInTerm(ctx, qtx, inv.ID, hid, newBounds); err != nil {
		return nil, err
	}

	details, err := qtx.UpdateTimeDepositDetails(ctx, db.UpdateTimeDepositDetailsParams{
		InvestmentID:   inv.ID,
		BankName:       p.BankName,
		Principal:      scaled.N4(p.Principal),
		InterestRate:   scaled.N8(p.InterestRate),
		TermMonths:     p.TermMonths,
		PlacementDate:  dbtime.NewDate(p.PlacementDate),
		MaturityDate:   dbtime.NewDate(p.MaturityDate),
		RolloverPolicy: p.RolloverPolicy,
	})
	if err != nil {
		return nil, fmt.Errorf("update time_deposit_details: %w", err)
	}

	tagID, err := applyTagChange(ctx, qtx, hid, user, TagGroupInvestment, inv.ID, p.Tag, inv.TagID, tx.Now)
	if err != nil {
		return nil, err
	}
	inv.TagID = tagID

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return &TimeDeposit{Investment: inv, Details: details}, nil
}

// revalidateHistoryInTerm asserts that every existing snapshot and transaction
// of a deposit still falls inside the given (typically just-edited) term window
// (issue #62). Used by UpdateTimeDeposit to refuse a term change that would
// strand history outside the new bounds. Runs on the caller's qtx so the
// rejection rolls back the in-flight update.
func (r *InvestmentRepo) revalidateHistoryInTerm(ctx context.Context, qtx *db.Queries, invID, hid uuid.UUID, bounds termBounds) error {
	snaps, err := qtx.ListInvestmentSnapshotsForInvestment(ctx, db.ListInvestmentSnapshotsForInvestmentParams{
		InvestmentID: invID,
		HouseholdID:  hid,
	})
	if err != nil {
		return fmt.Errorf("list snapshots for term revalidation: %w", err)
	}
	for _, s := range snaps {
		if err := bounds.checkSnapshotMonth(s.YearMonth.Time); err != nil {
			return err
		}
	}

	txns, err := qtx.ListInvestmentTransactionsForInvestment(ctx, db.ListInvestmentTransactionsForInvestmentParams{
		InvestmentID: invID,
		HouseholdID:  hid,
	})
	if err != nil {
		return fmt.Errorf("list transactions for term revalidation: %w", err)
	}
	for _, t := range txns {
		if err := bounds.checkTransactionDate(t.TransactionDate.Time); err != nil {
			return err
		}
	}
	return nil
}

// LinkRolloverSuccessor records that the matured deposit sourceID rolled over
// into the existing deposit successorID, by stamping the successor's
// rolled_from_investment_id (issue #65) — the manual counterpart to the create
// path's RolledFromInvestmentID. Closes the gap where a hand-created successor
// stayed unlinked and the source kept nagging with the rollover callout.
//
// Both positions must be household-scoped time deposits. The link is rejected
// (ErrInvalidRolloverLink) when it would form an illegal chain: a self-link, a
// successor already rolled over from somewhere, a source that already has a
// successor (the chain is 1:1 by concept), or a direct cycle. Returns the
// source TD, now carrying the resolved RolledTo ref.
func (r *InvestmentRepo) LinkRolloverSuccessor(ctx context.Context, sourceID, successorID uuid.UUID) (*TimeDeposit, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	if sourceID == successorID {
		return nil, ErrInvalidRolloverLink
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qtx := r.q.WithTx(tx.Tx)

	// Both ends must exist, be ours, and be time deposits. A cross-tenant or
	// wrong-subtype id is indistinguishable from a missing one (ErrNotFound).
	src, err := getOwnedTimeDeposit(ctx, qtx, sourceID, hid)
	if err != nil {
		return nil, err
	}
	succ, err := getOwnedTimeDeposit(ctx, qtx, successorID, hid)
	if err != nil {
		return nil, err
	}

	// The successor is already someone's rollover — don't silently re-point it.
	if succ.RolledFromInvestmentID != nil {
		return nil, ErrInvalidRolloverLink
	}
	// A direct cycle: the source itself rolled over from the successor.
	if src.RolledFromInvestmentID != nil && *src.RolledFromInvestmentID == successorID {
		return nil, ErrInvalidRolloverLink
	}
	// The source already has a successor — the chain is 1:1, so refuse a second.
	switch _, err := qtx.GetRolloverSuccessor(ctx, db.GetRolloverSuccessorParams{
		RolledFromInvestmentID: &sourceID,
		HouseholdID:            hid,
	}); {
	case err == nil:
		return nil, ErrInvalidRolloverLink
	case errors.Is(err, sql.ErrNoRows):
		// no successor yet — good, proceed
	default:
		return nil, fmt.Errorf("check existing rollover successor: %w", err)
	}

	if _, err := qtx.SetRolloverSource(ctx, db.SetRolloverSourceParams{
		ID:                     successorID,
		HouseholdID:            hid,
		RolledFromInvestmentID: &sourceID,
		UpdatedBy:              &user,
		Now:                    tx.Now,
	}); err != nil {
		return nil, fmt.Errorf("set rollover source: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	// Re-read the source so the response carries the freshly resolved RolledTo
	// ref (and the caller's rollover callout clears).
	return r.GetTimeDeposit(ctx, sourceID)
}

// getOwnedTimeDeposit fetches a household-scoped investment and asserts it is a
// time deposit, collapsing both "not yours / not found" and "wrong subtype"
// into ErrNotFound.
func getOwnedTimeDeposit(ctx context.Context, q *db.Queries, id, hid uuid.UUID) (db.Investment, error) {
	inv, err := q.GetInvestmentByID(ctx, db.GetInvestmentByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return db.Investment{}, ErrNotFound
		}
		return db.Investment{}, err
	}
	if inv.Subtype != "time_deposit" {
		return db.Investment{}, ErrNotFound
	}
	return inv, nil
}

func (r *InvestmentRepo) DeleteTimeDeposit(ctx context.Context, id uuid.UUID) error {
	if _, err := r.GetTimeDeposit(ctx, id); err != nil {
		return err
	}
	return r.softDeleteInvestment(ctx, id)
}
