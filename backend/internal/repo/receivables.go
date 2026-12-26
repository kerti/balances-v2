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

// ReceivableRepo wraps the generated queries for the Receivable position
// group. Receivables have no subtype and use inline metadata (no extension
// table). Receivable snapshots share their own per-group table (see
// ADR-0022) and live here since there are no subtypes to share with.
type ReceivableRepo struct {
	pool  *sql.DB
	q     *db.Queries
	clock dbtx.Clock
}

func NewReceivableRepo(pool *sql.DB, opts ...Option) *ReceivableRepo {
	return &ReceivableRepo{pool: pool, q: dbtx.NewQueries(pool), clock: clockOf(opts)}
}

type ReceivableListItem struct {
	Receivable     db.Receivable          `json:"receivable"`
	LatestSnapshot *db.ReceivableSnapshot `json:"latest_snapshot"`
}

type CreateReceivableParams struct {
	DisplayName      string
	Description      *string
	OwnershipType    string // "sole" | "joint"
	SoleOwnerUserID  *uuid.UUID
	NativeCurrency   string
	CounterpartyName string
	DueDate          *time.Time
	// EntryType declares what this Position's birth was — `acquired` (funded from
	// wealth already tracked here) or `newly_tracked` (already owned, or arrived
	// with the Household). Empty normalises to `acquired` (ADR-0053 §3).
	EntryType string
	// TagID, when set, tags the new Position in the same transaction (issue
	// #839). It must be a live Tag of the caller's household, else ErrNotFound.
	TagID *uuid.UUID
}

type UpdateReceivableParams struct {
	DisplayName      string
	Description      *string
	OwnershipType    string
	SoleOwnerUserID  *uuid.UUID
	CounterpartyName string
	DueDate          *time.Time
	// EntryType re-declares the Position's birth; nil leaves the existing
	// declaration alone. This control is the ONLY remedy for a mis-declared entry
	// — the engine cannot detect one — so it is deliberately editable after the
	// fact (ADR-0053 §3).
	EntryType *string
	// Tag re-tags the Position in the same transaction when Set: a uuid assigns,
	// null clears, absent leaves it alone (issue #839).
	Tag TagChange
}

// CreateReceivable is the no-history degenerate of
// CreateReceivableWithSnapshots (issue #366).
func (r *ReceivableRepo) CreateReceivable(ctx context.Context, p CreateReceivableParams) (*db.Receivable, error) {
	return r.CreateReceivableWithSnapshots(ctx, p, p.TagID, nil)
}

func (r *ReceivableRepo) GetReceivable(ctx context.Context, id uuid.UUID) (*db.Receivable, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.q.GetReceivableByID(ctx, db.GetReceivableByIDParams{ID: id, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}

func (r *ReceivableRepo) ListReceivables(ctx context.Context) ([]ReceivableListItem, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListReceivablesByHousehold(ctx, hid)
	if err != nil {
		return nil, fmt.Errorf("list receivables: %w", err)
	}
	if len(rows) == 0 {
		return []ReceivableListItem{}, nil
	}

	ids := make([]uuid.UUID, len(rows))
	for i, rv := range rows {
		ids[i] = rv.ID
	}

	snapshots, err := r.q.ListLatestReceivableSnapshotsByReceivableIDs(ctx, db.ListLatestReceivableSnapshotsByReceivableIDsParams{HouseholdID: hid, ReceivableIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list latest receivable snapshots: %w", err)
	}
	snapByID := make(map[uuid.UUID]db.ReceivableSnapshot, len(snapshots))
	for _, s := range snapshots {
		snapByID[s.ReceivableID] = s
	}

	out := make([]ReceivableListItem, 0, len(rows))
	for _, rv := range rows {
		item := ReceivableListItem{Receivable: rv}
		if s, ok := snapByID[rv.ID]; ok {
			s := s
			item.LatestSnapshot = &s
		}
		out = append(out, item)
	}
	return out, nil
}

func (r *ReceivableRepo) UpdateReceivable(ctx context.Context, id uuid.UUID, p UpdateReceivableParams) (*db.Receivable, error) {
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

	row, err := qtx.UpdateReceivable(ctx, db.UpdateReceivableParams{
		ID:               id,
		HouseholdID:      hid,
		DisplayName:      p.DisplayName,
		Description:      p.Description,
		OwnershipType:    p.OwnershipType,
		SoleOwnerUserID:  p.SoleOwnerUserID,
		CounterpartyName: p.CounterpartyName,
		DueDate:          dbtime.DatePtr(p.DueDate),
		UpdatedBy:        &user,
		EntryType:        p.EntryType,
		Now:              tx.Now,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update receivable: %w", err)
	}

	tagID, err := applyTagChange(ctx, qtx, hid, user, TagGroupReceivable, row.ID, p.Tag, row.TagID, tx.Now)
	if err != nil {
		return nil, err
	}
	row.TagID = tagID

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &row, nil
}

// DeleteReceivable soft-deletes a receivable and cascades the tombstone to its
// snapshots in one transaction (INV-SOFT-DELETE-05) — see softDeleteAsset for
// why the children go first.
func (r *ReceivableRepo) DeleteReceivable(ctx context.Context, id uuid.UUID) error {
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

	if _, err := qtx.CascadeSoftDeleteReceivableSnapshots(ctx, db.CascadeSoftDeleteReceivableSnapshotsParams{
		ReceivableID: id,
		HouseholdID:  hid,
		UpdatedBy:    &user,
		Now:          tx.Now,
	}); err != nil {
		return fmt.Errorf("cascade soft delete receivable snapshots: %w", err)
	}

	rows, err := qtx.SoftDeleteReceivable(ctx, db.SoftDeleteReceivableParams{
		ID:          id,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         tx.Now,
	})
	if err != nil {
		return fmt.Errorf("soft delete receivable: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit soft delete receivable: %w", err)
	}
	return nil
}

// ReceivableExport is everything export needs to render a full position
// workbook: the receivable row, the human-facing values for the two id-typed
// fields (owner email, tag name — resolved per the Detail-sheet conventions),
// and the full snapshot history.
type ReceivableExport struct {
	Receivable db.Receivable
	OwnerEmail string // sole_owner's email; "" for joint
	TagName    string // resolved tag name; "" when untagged
	Snapshots  []db.ReceivableSnapshot
}

// ExportReceivable gathers a receivable, its resolved owner email + tag name,
// and its snapshot history, scoped + ownership-checked to the caller's
// household (404 via GetReceivable when not owned).
func (r *ReceivableRepo) ExportReceivable(ctx context.Context, id uuid.UUID) (*ReceivableExport, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}

	receivable, err := r.GetReceivable(ctx, id)
	if err != nil {
		return nil, err
	}

	out := &ReceivableExport{Receivable: *receivable}

	if uid := receivable.SoleOwnerUserID; uid != nil {
		user, err := r.q.GetUserByID(ctx, *uid)
		if err != nil {
			return nil, fmt.Errorf("export: resolve owner: %w", err)
		}
		out.OwnerEmail = user.Email
	}

	if tid := receivable.TagID; tid != nil {
		tag, err := r.q.GetTagByID(ctx, db.GetTagByIDParams{ID: *tid, HouseholdID: hid})
		if err != nil {
			return nil, fmt.Errorf("export: resolve tag: %w", err)
		}
		out.TagName = tag.Name
	}

	snaps, err := r.q.ListReceivableSnapshotsForReceivable(ctx, db.ListReceivableSnapshotsForReceivableParams{
		ReceivableID: id,
		HouseholdID:  hid,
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
func (r *ReceivableRepo) LookupUserIDByEmail(ctx context.Context, email string) (id uuid.UUID, found bool, err error) {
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
func (r *ReceivableRepo) LookupTagIDByName(ctx context.Context, name string) (*uuid.UUID, error) {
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

// CreateReceivableWithSnapshots creates a receivable and seeds its snapshot
// history in a single transaction (all-or-nothing) — the commit path of the
// create-from-file import. It mirrors CreateReceivable, then optionally assigns
// the resolved Tag and upserts every snapshot row, all under one tx so a
// mid-batch failure leaves nothing behind. tagID nil leaves the position
// untagged; an empty snaps seeds no history.
func (r *ReceivableRepo) CreateReceivableWithSnapshots(ctx context.Context, p CreateReceivableParams, tagID *uuid.UUID, snaps []ImportSnapshotRow) (*db.Receivable, error) {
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
	row, err := qtx.CreateReceivable(ctx, db.CreateReceivableParams{
		HouseholdID:      hid,
		DisplayName:      p.DisplayName,
		Description:      p.Description,
		OwnershipType:    p.OwnershipType,
		SoleOwnerUserID:  p.SoleOwnerUserID,
		NativeCurrency:   p.NativeCurrency,
		CounterpartyName: p.CounterpartyName,
		DueDate:          dbtime.DatePtr(p.DueDate),
		CreatedBy:        &user,
		EntryType:        entryTypeOrDefault(p.EntryType),
		NewID:            uuid.New(),
		Now:              tx.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("create receivable: %w", err)
	}

	if tagID != nil {
		if err := assignTag(ctx, qtx, hid, user, TagGroupReceivable, row.ID, tagID, tx.Now); err != nil {
			return nil, err
		}
		row.TagID = tagID
	}

	for _, s := range snaps {
		if _, err := qtx.UpsertReceivableSnapshot(ctx, db.UpsertReceivableSnapshotParams{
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

// ----- receivable snapshots ----------------------------------------------

type CreateReceivableSnapshotParams struct {
	ReceivableID uuid.UUID
	YearMonth    time.Time
	Amount       decimal.Decimal
	Currency     string
	AsOfDate     *time.Time
	Description  *string
}

type UpdateReceivableSnapshotParams struct {
	SnapshotID  uuid.UUID
	Amount      decimal.Decimal
	Currency    string
	AsOfDate    *time.Time
	Description *string
}

func (r *ReceivableRepo) CreateReceivableSnapshot(ctx context.Context, p CreateReceivableSnapshotParams) (*db.ReceivableSnapshot, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("create receivable snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	// The parent first: a position that is not the caller's is a 404 whatever
	// the date or the month say, so neither rule below can tell a foreign id
	// from a missing one.
	if _, err := qtx.GetReceivableByID(ctx, db.GetReceivableByIDParams{ID: p.ReceivableID, HouseholdID: hid}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("create receivable snapshot: get receivable: %w", err)
	}
	if err := checkAsOfInMonth(p.YearMonth, p.AsOfDate); err != nil {
		return nil, err
	}
	_, err = qtx.GetReceivableSnapshotAtMonth(ctx, db.GetReceivableSnapshotAtMonthParams{
		ReceivableID: p.ReceivableID, YearMonth: dbtime.NewDate(p.YearMonth), HouseholdID: hid,
	})
	if err := monthTaken("create receivable snapshot: read month", err); err != nil {
		return nil, err
	}

	snap, err := qtx.CreateReceivableSnapshot(ctx, db.CreateReceivableSnapshotParams{
		ID:          p.ReceivableID,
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
		return nil, fmt.Errorf("create receivable snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create receivable snapshot: commit: %w", err)
	}
	return &snap, nil
}

func (r *ReceivableRepo) ListReceivableSnapshots(ctx context.Context, receivableID uuid.UUID) ([]db.ReceivableSnapshot, error) {
	_, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	return r.q.ListReceivableSnapshotsForReceivable(ctx, db.ListReceivableSnapshotsForReceivableParams{
		ReceivableID: receivableID,
		HouseholdID:  hid,
	})
}

// UpdateReceivableSnapshot replaces the live snapshot with the edited values
// (ADR-0058 §1): the old row is archived and a new one inserted in one
// transaction, so the snapshot's id changes and the response carries the
// displaced id. An edit that changes nothing writes nothing and returns the
// live row with a nil ReplacedID.
func (r *ReceivableRepo) UpdateReceivableSnapshot(ctx context.Context, p UpdateReceivableSnapshotParams) (*ReceivableSnapshotWrite, error) {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return nil, err
	}
	ctx, tx, err := dbtx.Begin(ctx, r.pool, r.clock)
	if err != nil {
		return nil, fmt.Errorf("update receivable snapshot: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx.Tx)

	cur, err := qtx.GetReceivableSnapshotByID(ctx, db.GetReceivableSnapshotByIDParams{ID: p.SnapshotID, HouseholdID: hid})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update receivable snapshot: load: %w", err)
	}
	snap, replacedID, _, err := replaceReceivableSnapshot(ctx, qtx, user, db.CreateReceivableSnapshotParams{
		ID:          cur.ReceivableID,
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
		return nil, fmt.Errorf("update receivable snapshot: commit: %w", err)
	}
	return &ReceivableSnapshotWrite{ReceivableSnapshot: snap, ReplacedID: replacedID}, nil
}

func (r *ReceivableRepo) DeleteReceivableSnapshot(ctx context.Context, snapshotID uuid.UUID) error {
	user, hid, err := currentUser(ctx)
	if err != nil {
		return err
	}
	rows, err := r.q.SoftDeleteReceivableSnapshot(ctx, db.SoftDeleteReceivableSnapshotParams{
		ID:          snapshotID,
		HouseholdID: hid,
		UpdatedBy:   &user,
		Now:         r.clock.Now(),
	})
	if err != nil {
		return fmt.Errorf("soft delete receivable snapshot: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}
