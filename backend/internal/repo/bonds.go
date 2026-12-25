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

// CouponDispositionPaysOut is the default coupon disposition (#66): coupons pay
// out to the bank account, no in-instrument accrual — the common Indonesian
// govt-primary case and the historical (pre-#66) behaviour.
const CouponDispositionPaysOut = "pays_out"

// defaultCouponDisposition backfills an empty disposition to the column default,
// so callers that omit it (older API clients, import templates predating #66)
// never push an empty string into the NOT NULL/CHECK-constrained column.
func defaultCouponDisposition(s string) string {
	if s == "" {
		return CouponDispositionPaysOut
	}
	return s
}

// Bond is the aggregate returned by Get/Create — the core investment row
// joined with its bond_details extension.
type Bond struct {
	Investment db.Investment `json:"investment"`
	Details    db.BondDetail `json:"details"`
	// OutstandingFace is the held nominal derived from the ledger (issue #27):
	// (Σ buy_qty − Σ sell_qty) × 1,000,000. Replaces the dropped
	// bond_details.face_value scalar.
	OutstandingFace decimal.Decimal `json:"outstanding_face"`
}

type BondListItem struct {
	Investment     db.Investment          `json:"investment"`
	Details        db.BondDetail          `json:"details"`
	LatestSnapshot *db.InvestmentSnapshot `json:"latest_snapshot"`
	// CostBasis is the avg-cost ledger replay (Σ amount, net of sells) — every
	// bond now carries a Buy at placement (issue #27), so it always replays;
	// mirrors lib/costBasis.ts (issue #18).
	CostBasis decimal.Decimal `json:"cost_basis"`
	// OutstandingFace is the held nominal derived from the ledger (issue #27).
	OutstandingFace decimal.Decimal `json:"outstanding_face"`
	// Ledger summary for the row (issue #67). LastTransactionDate is
	// YYYY-MM-DD, nil when there are none.
	TransactionCount    int     `json:"transaction_count"`
	LastTransactionDate *string `json:"last_transaction_date"`
}

type CreateBondParams struct {
	DisplayName     string
	Description     *string
	OwnershipType   string
	SoleOwnerUserID *uuid.UUID
	NativeCurrency  string
	RiskProfile     string
	BondType        string // "govt_primary" | "secondary_market"
	SeriesCode      *string
	Issuer          string
	CouponRate      decimal.Decimal
	CouponFrequency string // "monthly" | "quarterly" | "semi_annual" | "annual"
	// CouponDisposition is whether the coupon pays out to the bank account or
	// accrues inside the instrument (#66): "pays_out" | "accrues".
	CouponDisposition string
	MaturityDate      time.Time
	// FaceValue + PlacementDate seed the first Buy for a govt_primary bond
	// (issue #27): qty = FaceValue / 1,000,000, price_per_unit = 1,000,000 at
	// par. Ignored for secondary_market, where the user records the actual Buy
	// (with the real price) themselves. nil for secondary_market.
	FaceValue     *decimal.Decimal
	PlacementDate *time.Time
	// EntryType declares what this Position's birth was — `acquired` (funded from
	// wealth already tracked here) or `newly_tracked` (already owned, or arrived
	// with the Household). Empty normalises to `acquired` (ADR-0053 §3).
	EntryType string
	// TagID, when set, tags the new Position in the same transaction (issue
	// #839). It must be a live Tag of the caller's household, else ErrNotFound.
	TagID *uuid.UUID
}

type UpdateBondParams struct {
	DisplayName       string
	Description       *string
	OwnershipType     string
	SoleOwnerUserID   *uuid.UUID
	RiskProfile       string
	BondType          string
	SeriesCode        *string
	Issuer            string
	CouponRate        decimal.Decimal
	CouponFrequency   string
	CouponDisposition string
	MaturityDate      time.Time
	// EntryType re-declares the Position's birth; nil leaves the existing
	// declaration alone. This control is the ONLY remedy for a mis-declared entry
	// — the engine cannot detect one — so it is deliberately editable after the
	// fact (ADR-0053 §3).
	EntryType *string
	// Tag re-tags the Position in the same transaction when Set: a uuid assigns,
	// null clears, absent leaves it alone (issue #839).
	Tag TagChange
}

func (r *InvestmentRepo) CreateBond(ctx context.Context, p CreateBondParams) (*Bond, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	p.CouponDisposition = defaultCouponDisposition(p.CouponDisposition)

	// The term opens at the placement Buy this create seeds, so maturity must fall
	// strictly after it (#574). A secondary_market bond seeds no Buy and has no
	// term start yet.
	seedsPlacement := p.BondType == "govt_primary" && p.FaceValue != nil && p.PlacementDate != nil
	if seedsPlacement && !dayStart(p.MaturityDate).After(dayStart(*p.PlacementDate)) {
		return nil, fmt.Errorf("%w: maturity %s is not after placement %s",
			ErrInvalidBondTerm, p.MaturityDate.Format("2006-01-02"), p.PlacementDate.Format("2006-01-02"))
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qtx := r.q.WithTx(tx.Tx)
	inv, err := qtx.CreateInvestment(ctx, db.CreateInvestmentParams{
		HouseholdID:     hid,
		DisplayName:     p.DisplayName,
		Description:     p.Description,
		Subtype:         "bond",
		OwnershipType:   p.OwnershipType,
		SoleOwnerUserID: p.SoleOwnerUserID,
		NativeCurrency:  p.NativeCurrency,
		RiskProfile:     p.RiskProfile,
		CreatedBy:       &user,
		EntryType:       entryTypeOrDefault(p.EntryType),
		NewID:           uuid.New(),
		Now:             tx.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("create investment: %w", err)
	}

	details, err := qtx.CreateBondDetails(ctx, db.CreateBondDetailsParams{
		InvestmentID:      inv.ID,
		BondType:          p.BondType,
		SeriesCode:        p.SeriesCode,
		Issuer:            p.Issuer,
		CouponRate:        scaled.N8(p.CouponRate),
		CouponFrequency:   p.CouponFrequency,
		CouponDisposition: p.CouponDisposition,
		MaturityDate:      dbtime.NewDate(p.MaturityDate),
	})
	if err != nil {
		return nil, fmt.Errorf("create bond_details: %w", err)
	}

	// Seed the placement Buy for a govt_primary bond (issue #27): capital placed
	// at issuance is a cash_in transaction, never investment return. Recording it
	// as a Buy makes the placement-month snapshot 0→nominal net to 0 return and
	// lets outstanding nominal + cost basis derive from the ledger. At par:
	// qty = nominal / 1,000,000, price_per_unit = 1,000,000, amount = nominal.
	// secondary_market bonds are not seeded — the user records the real Buy.
	outstandingFace := decimal.Zero
	if seedsPlacement {
		qty := p.FaceValue.Div(bondFaceUnit)
		amount := *p.FaceValue
		price := bondFaceUnit
		if _, err := qtx.CreateInvestmentTransaction(ctx, db.CreateInvestmentTransactionParams{
			ID:              inv.ID,
			TransactionType: TxnTypeBuy,
			TransactionDate: dbtime.NewDate(*p.PlacementDate),
			Currency:        p.NativeCurrency,
			Amount:          scaled.N4Ptr(&amount),
			Quantity:        scaled.N8Ptr(&qty),
			PricePerUnit:    scaled.N4Ptr(&price),
			CreatedBy:       &user,
			HouseholdID:     hid,
			NewID:           uuid.New(),
			Now:             tx.Now,
		}); err != nil {
			return nil, fmt.Errorf("seed placement buy: %w", err)
		}
		outstandingFace = amount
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

	return &Bond{Investment: inv, Details: details, OutstandingFace: outstandingFace}, nil
}

func (r *InvestmentRepo) GetBond(ctx context.Context, id uuid.UUID) (*Bond, error) {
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
	if inv.Subtype != "bond" {
		return nil, ErrNotFound
	}

	details, err := r.q.GetBondDetailsByInvestmentID(ctx, inv.ID)
	if err != nil {
		return nil, fmt.Errorf("get bond_details: %w", err)
	}

	ledger, err := r.q.ListInvestmentTransactionsByInvestmentIDs(ctx, db.ListInvestmentTransactionsByInvestmentIDsParams{HouseholdID: hid, InvestmentIds: []uuid.UUID{inv.ID}})
	if err != nil {
		return nil, fmt.Errorf("list bond transactions: %w", err)
	}

	return &Bond{Investment: inv, Details: details, OutstandingFace: outstandingFaceFromLedger(ledger)}, nil
}

func (r *InvestmentRepo) ListBonds(ctx context.Context) ([]BondListItem, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	subtype := "bond"
	invs, err := r.q.ListInvestmentsByHousehold(ctx, db.ListInvestmentsByHouseholdParams{
		HouseholdID: hid,
		Subtype:     &subtype,
	})
	if err != nil {
		return nil, fmt.Errorf("list investments: %w", err)
	}
	if len(invs) == 0 {
		return []BondListItem{}, nil
	}

	ids := make([]uuid.UUID, len(invs))
	for i, x := range invs {
		ids[i] = x.ID
	}

	details, err := r.q.ListBondDetailsByInvestmentIDs(ctx, db.ListBondDetailsByInvestmentIDsParams{HouseholdID: hid, InvestmentIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list bond_details: %w", err)
	}
	detailByID := make(map[uuid.UUID]db.BondDetail, len(details))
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

	out := make([]BondListItem, 0, len(invs))
	for _, x := range invs {
		ledger := txnByID[x.ID]
		count, lastDate := transactionAggregates(ledger)
		item := BondListItem{
			Investment:          x,
			Details:             detailByID[x.ID],
			CostBasis:           costBasisFromLedger(ledger),
			OutstandingFace:     outstandingFaceFromLedger(ledger),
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

func (r *InvestmentRepo) UpdateBond(ctx context.Context, id uuid.UUID, p UpdateBondParams) (*Bond, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	p.CouponDisposition = defaultCouponDisposition(p.CouponDisposition)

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
	if inv.Subtype != "bond" {
		return nil, ErrNotFound
	}

	// A maturity edit moves the window's far end: it must stay after the earliest
	// Buy and leave every snapshot and transaction inside it (#574). Checked
	// against the new maturity before the write so the whole update rolls back.
	ledger, err := bondLedger(ctx, qtx, inv.ID, hid)
	if err != nil {
		return nil, err
	}
	if err := checkBondHistory(ctx, qtx, inv.ID, hid, p.MaturityDate, ledger); err != nil {
		return nil, err
	}

	details, err := qtx.UpdateBondDetails(ctx, db.UpdateBondDetailsParams{
		InvestmentID:      inv.ID,
		BondType:          p.BondType,
		SeriesCode:        p.SeriesCode,
		Issuer:            p.Issuer,
		CouponRate:        scaled.N8(p.CouponRate),
		CouponFrequency:   p.CouponFrequency,
		CouponDisposition: p.CouponDisposition,
		MaturityDate:      dbtime.NewDate(p.MaturityDate),
	})
	if err != nil {
		return nil, fmt.Errorf("update bond_details: %w", err)
	}

	tagID, err := applyTagChange(ctx, qtx, hid, user, TagGroupInvestment, inv.ID, p.Tag, inv.TagID, tx.Now)
	if err != nil {
		return nil, err
	}
	inv.TagID = tagID

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return &Bond{Investment: inv, Details: details, OutstandingFace: outstandingFaceFromLedger(ledger)}, nil
}

func (r *InvestmentRepo) DeleteBond(ctx context.Context, id uuid.UUID) error {
	if _, err := r.GetBond(ctx, id); err != nil {
		return err
	}
	return r.softDeleteInvestment(ctx, id)
}

// ---- Term window (#574) ----------------------------------------------------
//
// A bond has no placement column: its term opens at the date of its EARLIEST
// live Buy and closes at bond_details.maturity_date, both ends inclusive. A
// bond with no Buy (a secondary_market bond before its first purchase, or one
// whose only Buy was archived) has no lower bound, so only the maturity upper
// bound applies to it. The window is derived from the ledger on every check —
// never stored — so it cannot drift from the Buy it follows. Snapshots are held
// to it at month granularity, transactions to the day, exactly like a time
// deposit's term (INV-BONDS-03).

// positionBounds returns the term window the position's snapshots and
// transactions must lie in: a time deposit's stored placement..maturity, a
// bond's ledger-derived earliest-Buy..maturity, or unbounded for every other
// subtype.
func positionBounds(ctx context.Context, q *db.Queries, inv db.Investment) (termBounds, error) {
	if inv.Subtype == "bond" {
		return bondBounds(ctx, q, inv)
	}
	return timeDepositBounds(ctx, q, inv)
}

// bondBounds loads a bond's current window: its maturity and live ledger.
func bondBounds(ctx context.Context, q *db.Queries, inv db.Investment) (termBounds, error) {
	d, err := q.GetBondDetailsByInvestmentID(ctx, inv.ID)
	if err != nil {
		return termBounds{}, fmt.Errorf("load bond bounds: %w", err)
	}
	ledger, err := q.ListInvestmentTransactionsForInvestment(ctx, db.ListInvestmentTransactionsForInvestmentParams{
		InvestmentID: inv.ID,
		HouseholdID:  inv.HouseholdID,
	})
	if err != nil {
		return termBounds{}, fmt.Errorf("load bond ledger: %w", err)
	}
	return bondBoundsFromLedger(d.MaturityDate.Time, ledger), nil
}

// bondBoundsFromLedger is the window for the given maturity and ledger: it opens
// at the earliest Buy (zero when there is none).
func bondBoundsFromLedger(maturity time.Time, ledger []db.InvestmentTransaction) termBounds {
	b := termBounds{maturity: maturity, bond: true}
	for _, t := range ledger {
		if t.TransactionType != TxnTypeBuy {
			continue
		}
		if b.placement.IsZero() || t.TransactionDate.Before(b.placement) {
			b.placement = t.TransactionDate.Time
		}
	}
	return b
}

// checkBondOrder refuses an empty or inverted term: with a Buy on record, maturity
// must fall strictly after the earliest one.
func (b termBounds) checkBondOrder() error {
	if b.bond && !b.placement.IsZero() && !dayStart(b.maturity).After(dayStart(b.placement)) {
		return fmt.Errorf("%w: maturity %s is not after the earliest Buy %s",
			ErrInvalidBondTerm, b.maturity.Format("2006-01-02"), b.placement.Format("2006-01-02"))
	}
	return nil
}

// checkBondHistory asserts that a bond, as it WOULD stand with the given
// maturity and ledger (the caller's proposed state: a Buy added, moved or
// removed, or a new maturity), is a valid term and still holds every live
// snapshot and transaction: the window is non-empty, every ledger row lies
// inside it, and so does every live snapshot month. Used by every edit that can
// move either end of the window, so none can strand history outside it.
func checkBondHistory(ctx context.Context, q *db.Queries, invID, hid uuid.UUID, maturity time.Time, ledger []db.InvestmentTransaction) error {
	b := bondBoundsFromLedger(maturity, ledger)
	if err := b.checkBondOrder(); err != nil {
		return err
	}
	for _, t := range ledger {
		if err := b.checkTransactionDate(t.TransactionDate.Time); err != nil {
			return err
		}
	}
	snaps, err := q.ListInvestmentSnapshotsForInvestment(ctx, db.ListInvestmentSnapshotsForInvestmentParams{
		InvestmentID: invID,
		HouseholdID:  hid,
	})
	if err != nil {
		return fmt.Errorf("list snapshots for bond term check: %w", err)
	}
	for _, s := range snaps {
		if err := b.checkSnapshotMonth(s.YearMonth.Time); err != nil {
			return err
		}
	}
	return nil
}

// bondLedger is the live ledger of a bond, household-scoped in SQL.
func bondLedger(ctx context.Context, q *db.Queries, invID, hid uuid.UUID) ([]db.InvestmentTransaction, error) {
	ledger, err := q.ListInvestmentTransactionsForInvestment(ctx, db.ListInvestmentTransactionsForInvestmentParams{
		InvestmentID: invID,
		HouseholdID:  hid,
	})
	if err != nil {
		return nil, fmt.Errorf("list bond ledger: %w", err)
	}
	return ledger, nil
}

// checkBondLedgerEdit validates a proposed Buy/ledger change on a bond against
// its current maturity: mutate receives a copy of the live ledger and returns
// the ledger as it would stand afterwards.
func checkBondLedgerEdit(ctx context.Context, q *db.Queries, inv db.Investment, mutate func([]db.InvestmentTransaction) []db.InvestmentTransaction) error {
	d, err := q.GetBondDetailsByInvestmentID(ctx, inv.ID)
	if err != nil {
		return fmt.Errorf("load bond maturity: %w", err)
	}
	ledger, err := bondLedger(ctx, q, inv.ID, inv.HouseholdID)
	if err != nil {
		return err
	}
	return checkBondHistory(ctx, q, inv.ID, inv.HouseholdID, d.MaturityDate.Time, mutate(ledger))
}
