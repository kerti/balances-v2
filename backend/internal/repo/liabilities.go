package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// LiabilityRepo wraps the generated queries for the Liability position group.
// Liabilities use inline metadata (no extension table) and carry a subtype
// enum ('personal' | 'institutional'). Liability snapshots share their own
// per-group table (see ADR-0022) and live here since they're not
// subtype-specific.
type LiabilityRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewLiabilityRepo(pool *sql.DB, opts ...Option) *LiabilityRepo {
	return &LiabilityRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

// LiabilityListItem extends a Liability row with the most-recent Snapshot if
// any (for list views).
type LiabilityListItem struct {
	Liability      db.Liability          `json:"liability"`
	LatestSnapshot *db.LiabilitySnapshot `json:"latest_snapshot"`
}

type CreateLiabilityParams struct {
	DisplayName      string
	Description      *string
	Subtype          string // "personal" | "institutional"
	OwnershipType    string // "sole" | "joint"
	SoleOwnerUserID  *uuid.UUID
	NativeCurrency   string
	CounterpartyName string
	Principal        *decimal.Decimal
	InterestRate     *decimal.Decimal
	TermMonths       *int32
	StartDate        *time.Time
	MaturityDate     *time.Time
	// EntryType declares what this Position's birth was — `acquired` (funded from
	// wealth already tracked here) or `newly_tracked` (already owned, or arrived
	// with the Household). Empty normalises to `acquired` (ADR-0053 §3).
	EntryType string
	// TagID, when set, tags the new Position in the same transaction (issue
	// #839). It must be a live Tag of the caller's household, else ErrNotFound.
	TagID *uuid.UUID
}

type UpdateLiabilityParams struct {
	DisplayName      string
	Description      *string
	OwnershipType    string
	SoleOwnerUserID  *uuid.UUID
	CounterpartyName string
	Principal        *decimal.Decimal
	InterestRate     *decimal.Decimal
	TermMonths       *int32
	StartDate        *time.Time
	MaturityDate     *time.Time
	// EntryType re-declares the Position's birth; nil leaves the existing
	// declaration alone. This control is the ONLY remedy for a mis-declared entry
	// — the engine cannot detect one — so it is deliberately editable after the
	// fact (ADR-0053 §3).
	EntryType *string
	// Tag re-tags the Position in the same transaction when Set: a uuid assigns,
	// null clears, absent leaves it alone (issue #839).
	Tag TagChange
}

// CreateLiability is the no-history degenerate of
// CreateLiabilityWithSnapshots (issue #366).
func (r *LiabilityRepo) CreateLiability(ctx context.Context, p CreateLiabilityParams) (*db.Liability, error) {
	return r.CreateLiabilityWithSnapshots(ctx, p, p.TagID, nil)
}

func (r *LiabilityRepo) GetLiability(ctx context.Context, id uuid.UUID) (*db.Liability, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.GetLiabilityByID(ctx, db.GetLiabilityByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}

func (r *LiabilityRepo) ListLiabilities(ctx context.Context, subtype *string) ([]LiabilityListItem, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListLiabilitiesByHousehold(ctx, db.ListLiabilitiesByHouseholdParams{
		HouseholdID: hid,
		Subtype:     subtype,
	})
	if err != nil {
		return nil, fmt.Errorf("list liabilities: %w", err)
	}
	if len(rows) == 0 {
		return []LiabilityListItem{}, nil
	}

	ids := make([]uuid.UUID, len(rows))
	for i, l := range rows {
		ids[i] = l.ID
	}

	snapshots, err := r.q.ListLatestLiabilitySnapshotsByLiabilityIDs(ctx, db.ListLatestLiabilitySnapshotsByLiabilityIDsParams{HouseholdID: hid, LiabilityIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list latest liability snapshots: %w", err)
	}
	snapByID := make(map[uuid.UUID]db.LiabilitySnapshot, len(snapshots))
	for _, s := range snapshots {
		snapByID[s.LiabilityID] = s
	}

	out := make([]LiabilityListItem, 0, len(rows))
	for _, l := range rows {
		item := LiabilityListItem{Liability: l}
		if s, ok := snapByID[l.ID]; ok {
			s := s
			item.LatestSnapshot = &s
		}
		out = append(out, item)
	}
	return out, nil
}

func (r *LiabilityRepo) UpdateLiability(ctx context.Context, id uuid.UUID, p UpdateLiabilityParams) (*db.Liability, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	row, err := qtx.UpdateLiability(ctx, db.UpdateLiabilityParams{
		ID:               id,
		HouseholdID:      hid,
		DisplayName:      p.DisplayName,
		Description:      p.Description,
		OwnershipType:    p.OwnershipType,
		SoleOwnerUserID:  p.SoleOwnerUserID,
		CounterpartyName: p.CounterpartyName,
		Principal:        scaled.N4Ptr(p.Principal),
		InterestRate:     scaled.N8Ptr(p.InterestRate),
		TermMonths:       p.TermMonths,
		StartDate:        dbtime.DatePtr(p.StartDate),
		MaturityDate:     dbtime.DatePtr(p.MaturityDate),
		UpdatedBy:        &user,
		EntryType:        p.EntryType,
		Now:              tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update liability: %w", err)
	}

	tagID, err := applyTagChange(ctx, qtx, hid, user, TagGroupLiability, row.ID, p.Tag, row.TagID, tx.Now)
	if err != nil {
		return nil, err
	}
	row.TagID = tagID

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &row, nil
}

// DeleteLiability soft-deletes a liability and cascades the tombstone to its
// snapshots in one transaction (INV-SOFT-DELETE-05) — see softDeleteAsset for
// why the children go first.
func (r *LiabilityRepo) DeleteLiability(ctx context.Context, id uuid.UUID) error {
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

	if _, err := qtx.CascadeSoftDeleteLiabilitySnapshots(ctx, db.CascadeSoftDeleteLiabilitySnapshotsParams{
		LiabilityID: id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade soft delete liability snapshots: %w", err)
	}

	rows, err := qtx.SoftDeleteLiability(ctx, db.SoftDeleteLiabilityParams{
		ID:          id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	})
	if err != nil {
		return fmt.Errorf("soft delete liability: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit soft delete liability: %w", err)
	}
	return nil
}

// LiabilityExport is everything export needs to render a full position
// workbook: the liability row, the human-facing values for the two id-typed
// fields (owner email, tag name — resolved per the Detail-sheet conventions),
// and the full snapshot history.
type LiabilityExport struct {
	Liability  db.Liability
	OwnerEmail string // sole_owner's email; "" for joint
	TagName    string // resolved tag name; "" when untagged
	Snapshots  []db.LiabilitySnapshot
}

// ExportLiability gathers a liability, its resolved owner email + tag name, and
// its snapshot history, scoped + ownership-checked to the caller's household
// (404 via GetLiability when not owned).
func (r *LiabilityRepo) ExportLiability(ctx context.Context, id uuid.UUID) (*LiabilityExport, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	liability, err := r.GetLiability(ctx, id)
	if err != nil {
		return nil, err
	}

	out := &LiabilityExport{Liability: *liability}

	if uid := liability.SoleOwnerUserID; uid != nil {
		user, err := r.q.GetUserByID(ctx, *uid)
		if err != nil {
			return nil, fmt.Errorf("export: resolve owner: %w", err)
		}
		out.OwnerEmail = user.Email
	}

	if tid := liability.TagID; tid != nil {
		tag, err := r.q.GetTagByID(ctx, db.GetTagByIDParams{ID: *tid, HouseholdID: hid})
		if err != nil {
			return nil, fmt.Errorf("export: resolve tag: %w", err)
		}
		out.TagName = tag.Name
	}

	snaps, err := r.q.ListLiabilitySnapshotsForLiability(ctx, db.ListLiabilitySnapshotsForLiabilityParams{
		LiabilityID: id,
		HouseholdID: hid,
	})
	if err != nil {
		return nil, fmt.Errorf("export: list snapshots: %w", err)
	}
	out.Snapshots = snaps

	return out, nil
}

// LookupUserIDByEmail resolves a household member's email back to their user id
// — the inverse of the Detail-sheet's sole_owner convention. Case-insensitive
// on a trimmed email; found is false when no member of the caller's household
// has that email (the handler turns that into a per-field error, not a 404).
func (r *LiabilityRepo) LookupUserIDByEmail(ctx context.Context, email string) (id uuid.UUID, found bool, err error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return uuid.Nil, false, err
	}
	users, err := r.q.ListUsersByHousehold(ctx, hid)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("lookup user by email: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(email))
	for _, u := range users {
		if strings.ToLower(u.Email) == want {
			return u.ID, true, nil
		}
	}
	return uuid.Nil, false, nil
}

// LookupTagIDByName resolves a Tag name back to its id within the caller's
// household — the inverse of the Detail-sheet's tag convention. Returns
// (nil, nil) when no Tag matches: per the create-import contract an unmatched
// tag is left unassigned rather than erroring. Exact match on a trimmed name.
func (r *LiabilityRepo) LookupTagIDByName(ctx context.Context, name string) (*uuid.UUID, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	want := strings.TrimSpace(name)
	if want == "" {
		return nil, nil
	}
	tags, err := r.q.ListTagsByHousehold(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("lookup tag by name: %w", err)
	}
	for _, tg := range tags {
		if tg.Name == want {
			tid := tg.ID
			return &tid, nil
		}
	}
	return nil, nil
}

// CreateLiabilityWithSnapshots creates a liability and seeds its snapshot
// history in a single transaction (all-or-nothing) — the commit path of the
// create-from-file import. It mirrors CreateLiability, then optionally assigns
// the resolved Tag and upserts every snapshot row, all under one tx so a
// mid-batch failure leaves nothing behind. tagID nil leaves the position
// untagged; an empty snaps seeds no history.
func (r *LiabilityRepo) CreateLiabilityWithSnapshots(ctx context.Context, p CreateLiabilityParams, tagID *uuid.UUID, snaps []ImportSnapshotRow) (*db.Liability, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qtx := r.q.WithTx(tx.Tx)
	row, err := qtx.CreateLiability(ctx, db.CreateLiabilityParams{
		HouseholdID:      hid,
		DisplayName:      p.DisplayName,
		Description:      p.Description,
		Subtype:          p.Subtype,
		OwnershipType:    p.OwnershipType,
		SoleOwnerUserID:  p.SoleOwnerUserID,
		NativeCurrency:   p.NativeCurrency,
		CounterpartyName: p.CounterpartyName,
		Principal:        scaled.N4Ptr(p.Principal),
		InterestRate:     scaled.N8Ptr(p.InterestRate),
		TermMonths:       p.TermMonths,
		StartDate:        dbtime.DatePtr(p.StartDate),
		MaturityDate:     dbtime.DatePtr(p.MaturityDate),
		CreatedBy:        &user,
		EntryType:        entryTypeOrDefault(p.EntryType),
		NewID:            uuid.New(),
		Now:              tx.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("create liability: %w", err)
	}

	if tagID != nil {
		if err := assignTag(ctx, qtx, hid, user, TagGroupLiability, row.ID, tagID, tx.Now); err != nil {
			return nil, err
		}
		row.TagID = tagID
	}

	for _, s := range snaps {
		if _, err := qtx.UpsertLiabilitySnapshot(ctx, db.UpsertLiabilitySnapshotParams{
			ID:          row.ID,
			YearMonth:   dbtime.NewDate(s.YearMonth),
			Amount:      scaled.N4(s.Amount),
			Currency:    s.Currency,
			AsOfDate:    dbtime.DatePtr(s.AsOfDate),
			Description: s.Description,
			CreatedBy:   &user,
			HouseholdID: hid,
			NewID:       uuid.New(),
			Now:         tx.Now,
		}); err != nil {
			return nil, fmt.Errorf("import: upsert %s: %w", s.YearMonth.Format("2006-01"), err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return &row, nil
}

// ----- liability snapshots -----------------------------------------------

type CreateLiabilitySnapshotParams struct {
	LiabilityID uuid.UUID
	YearMonth   time.Time
	Amount      decimal.Decimal
	Currency    string
	AsOfDate    *time.Time
	Description *string
}

type UpdateLiabilitySnapshotParams struct {
	SnapshotID  uuid.UUID
	Amount      decimal.Decimal
	Currency    string
	AsOfDate    *time.Time
	Description *string
}

func (r *LiabilityRepo) CreateLiabilitySnapshot(ctx context.Context, p CreateLiabilitySnapshotParams) (*db.LiabilitySnapshot, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("create liability snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	// The parent first: a position that is not the caller's is a 404 whatever
	// the date or the month say, so neither rule below can tell a foreign id
	// from a missing one.
	if _, err := qtx.GetLiabilityByID(ctx, db.GetLiabilityByIDParams{ID: p.LiabilityID, HouseholdID: hid}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("create liability snapshot: get liability: %w", err)
	}
	if err := checkAsOfInMonth(p.YearMonth, p.AsOfDate); err != nil {
		return nil, err
	}
	_, err = qtx.GetLiabilitySnapshotAtMonth(ctx, db.GetLiabilitySnapshotAtMonthParams{
		LiabilityID: p.LiabilityID, YearMonth: dbtime.NewDate(p.YearMonth), HouseholdID: hid,
	})
	if err := monthTaken("create liability snapshot: read month", err); err != nil {
		return nil, err
	}

	snap, err := qtx.CreateLiabilitySnapshot(ctx, db.CreateLiabilitySnapshotParams{
		ID:          p.LiabilityID,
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
		return nil, fmt.Errorf("create liability snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create liability snapshot: commit: %w", err)
	}
	return &snap, nil
}

func (r *LiabilityRepo) ListLiabilitySnapshots(ctx context.Context, liabilityID uuid.UUID) ([]db.LiabilitySnapshot, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	return r.q.ListLiabilitySnapshotsForLiability(ctx, db.ListLiabilitySnapshotsForLiabilityParams{
		LiabilityID: liabilityID,
		HouseholdID: hid,
	})
}

// UpdateLiabilitySnapshot replaces the live snapshot with the edited values
// (ADR-0058 §1): the old row is archived and a new one inserted in one
// transaction, so the snapshot's id changes and the response carries the
// displaced id. An edit that changes nothing writes nothing and returns the
// live row with a nil ReplacedID.
func (r *LiabilityRepo) UpdateLiabilitySnapshot(ctx context.Context, p UpdateLiabilitySnapshotParams) (*LiabilitySnapshotWrite, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("update liability snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	cur, err := qtx.GetLiabilitySnapshotByID(ctx, db.GetLiabilitySnapshotByIDParams{ID: p.SnapshotID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update liability snapshot: load: %w", err)
	}
	snap, replacedID, _, err := replaceLiabilitySnapshot(ctx, qtx, user, db.CreateLiabilitySnapshotParams{
		ID:          cur.LiabilityID,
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
		return nil, fmt.Errorf("update liability snapshot: commit: %w", err)
	}
	return &LiabilitySnapshotWrite{LiabilitySnapshot: snap, ReplacedID: replacedID}, nil
}

func (r *LiabilityRepo) DeleteLiabilitySnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteLiabilitySnapshot(ctx, db.SoftDeleteLiabilitySnapshotParams{
		ID:          snapshotID,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         r.clock.Now(),
	})
	if err != nil {
		return fmt.Errorf("soft delete liability snapshot: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}
