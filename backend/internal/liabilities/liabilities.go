// Package liabilities exposes HTTP handlers for the Liability position group.
// Liabilities have no extension table — all metadata is inline on the core
// row — and carry a subtype enum ('personal' | 'institutional'). Snapshots
// share the per-group liability_snapshots table and are exposed under
// /api/liabilities/{id}/snapshots (per the M4.2 design — per-group snapshot
// routes mirror the per-group snapshot tables in ADR-0022).
package liabilities

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/dateguard"
	"github.com/kerti/balances-v2/backend/internal/httperr"
	"github.com/kerti/balances-v2/backend/internal/httpmove"
	"github.com/kerti/balances-v2/backend/internal/httpundo"
	"github.com/kerti/balances-v2/backend/internal/repo"
)

type Handlers struct {
	repo     *repo.LiabilityRepo
	validate *validator.Validate
	now      func() time.Time
}

// Option mutates a Handlers during construction. Used by tests to inject a
// fake clock for the future-date validation; production wiring takes the
// zero-option path and gets the real time.Now.
type Option func(*Handlers)

// WithNow overrides the clock used for future-date validation on snapshots.
func WithNow(fn func() time.Time) Option {
	return func(h *Handlers) { h.now = fn }
}

func New(r *repo.LiabilityRepo, opts ...Option) *Handlers {
	h := &Handlers{
		repo:     r,
		validate: httperr.NewValidator(),
		now:      time.Now,
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

func (h *Handlers) Mount(r chi.Router) {
	r.Route("/liabilities", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Post("/", h.handleCreate)
		r.Get("/", h.handleList)
		// Create-from-file import: upload a position workbook from the list
		// screen and create a brand-new liability (Detail sheet) + seed its
		// snapshots (Snapshots sheet) atomically. Static segment, so no clash
		// with POST "/" or the /{id} routes.
		r.Post("/import", h.handleImportCreate)
		// Per-liability monthly value series for the Liabilities Home time
		// graphs (epic #204). Value-only — liabilities carry no cost basis.
		// Static single segment, so no clash with the /{id}/… routes below.
		r.Get("/time-series", h.handleLiabilityTimeSeries)
		// Bulk monthly-entry (ADR-0046): one save for many positions of the
		// Liability group. Static two-segment "snapshots/…" paths, so chi
		// prefers them over the /{id}/… param routes below.
		r.Get("/snapshots/entry", h.handleEntryList)
		r.Post("/snapshots/bulk", h.handleBulkCreateSnapshots)
		r.Route("/{id}", func(r chi.Router) {
			r.Get("/", h.handleGet)
			r.Patch("/", h.handleUpdate)
			r.Delete("/", h.handleDelete)
			r.Post("/undo-delete", httpundo.Delete("undo delete liability", "id", "id", h.repository, (*repo.LiabilityRepo).UndoDeleteLiability))
			r.Patch("/lifecycle", h.handleUpdateLifecycle)
			// Export the full position workbook (Detail + Snapshots) in the
			// importer's format, so it round-trips back through the snapshot
			// import on the detail page.
			r.Get("/export", h.handleExport)
			r.Route("/snapshots", func(r chi.Router) {
				r.Post("/", h.handleCreateSnapshot)
				r.Get("/", h.handleListSnapshots)
				r.Patch("/{snapshotID}", h.handleUpdateSnapshot)
				r.Delete("/{snapshotID}", h.handleDeleteSnapshot)
				r.Post("/{snapshotID}/undo-delete", httpundo.Delete("undo delete liability snapshot", "snapshotID", "snapshot_id", h.repository, (*repo.LiabilityRepo).UndoDeleteLiabilitySnapshot))
				r.Post("/{snapshotID}/undo-replace", httpundo.Replace("undo replace liability snapshot", "snapshotID", "snapshot_id", h.repository, (*repo.LiabilityRepo).UndoReplaceLiabilitySnapshot))
				r.Post("/{snapshotID}/move", httpmove.Move("move liability snapshot", "snapshotID", "snapshot_id", h.repository, h.clock, (*repo.LiabilityRepo).MoveLiabilitySnapshot))
				r.Post("/{snapshotID}/undo-move", httpmove.Undo("undo move liability snapshot", "snapshotID", "snapshot_id", h.repository, (*repo.LiabilityRepo).UndoMoveLiabilitySnapshot))
				// Bulk import (M6 side item): download a scoped .xlsx
				// template, then upload a filled one. Static segments, so no
				// clash with the /{snapshotID} routes above.
				r.Get("/import-template", h.handleImportTemplate)
				r.Post("/import", h.handleImportSnapshots)
			})
		})
	})
}

// ----- requests -----------------------------------------------------------

type createReq struct {
	DisplayName      string           `json:"display_name"            validate:"required"`
	Description      *string          `json:"description"`
	Subtype          string           `json:"subtype"                 validate:"required,oneof=personal institutional"`
	OwnershipType    string           `json:"ownership_type"          validate:"required,oneof=sole joint"`
	SoleOwnerUserID  *uuid.UUID       `json:"sole_owner_user_id"      validate:"required_if=OwnershipType sole"`
	NativeCurrency   string           `json:"native_currency"         validate:"required,iso4217"`
	CounterpartyName string           `json:"counterparty_name"       validate:"required"`
	Principal        *decimal.Decimal `json:"principal" validate:"omitempty,money"`
	InterestRate     *decimal.Decimal `json:"interest_rate" validate:"omitempty,dec8"`
	TermMonths       *int32           `json:"term_months"`
	StartDate        *string          `json:"start_date"`
	MaturityDate     *string          `json:"maturity_date"`
	// EntryType declares where the Position came from (ADR-0053 §3). Optional on
	// the wire: absent means `acquired`, the column DEFAULT and the pre-ADR-0053
	// behaviour, so a client that never learned the field still creates genuine
	// acquisitions.
	EntryType string `json:"entry_type" validate:"omitempty,oneof=acquired newly_tracked"`
	// TagID tags the new Position in the same transaction. Optional; null or
	// absent leaves it untagged. It must be a Tag of the caller's household or
	// the request is a 404 (issue #839).
	TagID repo.TagChange `json:"tag_id"`
}

type updateReq struct {
	DisplayName      string           `json:"display_name"            validate:"required"`
	Description      *string          `json:"description"`
	OwnershipType    string           `json:"ownership_type"          validate:"required,oneof=sole joint"`
	SoleOwnerUserID  *uuid.UUID       `json:"sole_owner_user_id"      validate:"required_if=OwnershipType sole"`
	CounterpartyName string           `json:"counterparty_name"       validate:"required"`
	Principal        *decimal.Decimal `json:"principal" validate:"omitempty,money"`
	InterestRate     *decimal.Decimal `json:"interest_rate" validate:"omitempty,dec8"`
	TermMonths       *int32           `json:"term_months"`
	StartDate        *string          `json:"start_date"`
	MaturityDate     *string          `json:"maturity_date"`
	// EntryType re-declares where the Position came from. Absent (null) leaves the
	// existing declaration alone rather than resetting it to `acquired` — silently
	// undoing a `newly_tracked` declaration is the residual ADR-0053 warns about.
	EntryType *string `json:"entry_type" validate:"omitempty,oneof=acquired newly_tracked"`
	// TagID re-tags the Position in the same transaction. Absent leaves the Tag
	// unchanged; null clears it; a uuid assigns it (a Tag of the caller's
	// household, else 404). Our dialogs always send it (issue #839).
	TagID repo.TagChange `json:"tag_id"`
}

// ----- core CRUD ----------------------------------------------------------

func (h *Handlers) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}

	startDate, ok := parseOptionalDate(req.StartDate)
	if !ok {
		writeInvalidDate(w, "start_date")
		return
	}
	maturityDate, ok := parseOptionalDate(req.MaturityDate)
	if !ok {
		writeInvalidDate(w, "maturity_date")
		return
	}

	row, err := h.repo.CreateLiability(r.Context(), repo.CreateLiabilityParams{
		DisplayName:      req.DisplayName,
		Description:      req.Description,
		Subtype:          req.Subtype,
		OwnershipType:    req.OwnershipType,
		SoleOwnerUserID:  req.SoleOwnerUserID,
		NativeCurrency:   req.NativeCurrency,
		CounterpartyName: req.CounterpartyName,
		Principal:        req.Principal,
		InterestRate:     req.InterestRate,
		TermMonths:       req.TermMonths,
		StartDate:        startDate,
		MaturityDate:     maturityDate,
		EntryType:        req.EntryType,
		TagID:            req.TagID.ID,
	})
	if err != nil {
		httperr.WriteRepo(w, "create liability", err)
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

func (h *Handlers) handleList(w http.ResponseWriter, r *http.Request) {
	var subtype *string
	if s := r.URL.Query().Get("subtype"); s != "" {
		subtype = &s
	}
	list, err := h.repo.ListLiabilities(r.Context(), subtype)
	if err != nil {
		httperr.WriteRepo(w, "list liabilities", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleLiabilityTimeSeries returns the per-liability monthly value series for
// every liability in the household (epic #204), feeding the Liabilities Home
// time graphs without a per-liability fan-out. Value-only — no cost basis.
func (h *Handlers) handleLiabilityTimeSeries(w http.ResponseWriter, r *http.Request) {
	series, err := h.repo.LiabilityTimeSeries(r.Context())
	if err != nil {
		httperr.WriteRepo(w, "liability time series", err)
		return
	}
	writeJSON(w, http.StatusOK, series)
}

func (h *Handlers) handleGet(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	row, err := h.repo.GetLiability(r.Context(), id)
	if err != nil {
		httperr.WriteRepo(w, "get liability", err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *Handlers) handleUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	var req updateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}
	startDate, ok := parseOptionalDate(req.StartDate)
	if !ok {
		writeInvalidDate(w, "start_date")
		return
	}
	maturityDate, ok := parseOptionalDate(req.MaturityDate)
	if !ok {
		writeInvalidDate(w, "maturity_date")
		return
	}

	row, err := h.repo.UpdateLiability(r.Context(), id, repo.UpdateLiabilityParams{
		DisplayName:      req.DisplayName,
		Description:      req.Description,
		OwnershipType:    req.OwnershipType,
		SoleOwnerUserID:  req.SoleOwnerUserID,
		CounterpartyName: req.CounterpartyName,
		Principal:        req.Principal,
		InterestRate:     req.InterestRate,
		TermMonths:       req.TermMonths,
		StartDate:        startDate,
		MaturityDate:     maturityDate,
		EntryType:        req.EntryType,
		Tag:              req.TagID,
	})
	if err != nil {
		httperr.WriteRepo(w, "update liability", err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *Handlers) handleDelete(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	if err := h.repo.DeleteLiability(r.Context(), id); err != nil {
		httperr.WriteRepo(w, "delete liability", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ----- snapshots ----------------------------------------------------------

type createSnapshotReq struct {
	YearMonth   string           `json:"year_month"  validate:"required"`
	Amount      *decimal.Decimal `json:"amount"      validate:"required,money"`
	Currency    string           `json:"currency"    validate:"required,iso4217"`
	AsOfDate    *string          `json:"as_of_date"`
	Description *string          `json:"description"`
}

type updateSnapshotReq struct {
	Amount      *decimal.Decimal `json:"amount"      validate:"required,money"`
	Currency    string           `json:"currency"    validate:"required,iso4217"`
	AsOfDate    *string          `json:"as_of_date"`
	Description *string          `json:"description"`
}

func (h *Handlers) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	var req createSnapshotReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}
	ym, err := parseYearMonth(req.YearMonth)
	if err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidYearMonth, nil)
		return
	}
	if dateguard.IsFutureMonth(ym, h.now()) {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeFutureYearMonth, nil)
		return
	}
	asOf, ok := parseOptionalDate(req.AsOfDate)
	if !ok {
		writeInvalidDate(w, "as_of_date")
		return
	}
	if asOf != nil && dateguard.IsFuture(*asOf, h.now()) {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeSnapshotFutureDate, nil)
		return
	}

	snap, err := h.repo.CreateLiabilitySnapshot(r.Context(), repo.CreateLiabilitySnapshotParams{
		LiabilityID: id,
		YearMonth:   ym,
		Amount:      *req.Amount,
		Currency:    req.Currency,
		AsOfDate:    asOf,
		Description: req.Description,
	})
	if err != nil {
		httperr.WriteRepo(w, "create liability snapshot", err)
		return
	}
	writeJSON(w, http.StatusCreated, snap)
}

func (h *Handlers) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	snaps, err := h.repo.ListLiabilitySnapshots(r.Context(), id)
	if err != nil {
		httperr.WriteRepo(w, "list liability snapshots", err)
		return
	}
	writeJSON(w, http.StatusOK, snaps)
}

func (h *Handlers) handleUpdateSnapshot(w http.ResponseWriter, r *http.Request) {
	snapshotID, err := parseIDParam(r, "snapshotID")
	if err != nil {
		writeInvalidID(w, "snapshot_id")
		return
	}
	var req updateSnapshotReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}
	asOf, ok := parseOptionalDate(req.AsOfDate)
	if !ok {
		writeInvalidDate(w, "as_of_date")
		return
	}
	if asOf != nil && dateguard.IsFuture(*asOf, h.now()) {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeSnapshotFutureDate, nil)
		return
	}

	snap, err := h.repo.UpdateLiabilitySnapshot(r.Context(), repo.UpdateLiabilitySnapshotParams{
		SnapshotID:  snapshotID,
		Amount:      *req.Amount,
		Currency:    req.Currency,
		AsOfDate:    asOf,
		Description: req.Description,
	})
	if err != nil {
		httperr.WriteRepo(w, "update liability snapshot", err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (h *Handlers) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	snapshotID, err := parseIDParam(r, "snapshotID")
	if err != nil {
		writeInvalidID(w, "snapshot_id")
		return
	}
	if err := h.repo.DeleteLiabilitySnapshot(r.Context(), snapshotID); err != nil {
		httperr.WriteRepo(w, "delete liability snapshot", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ----- helpers ------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// writeInvalidID / writeInvalidDate are small shims around httperr.Write so
// the "invalid path-param" and "unparseable date body field" call sites
// stay at one level of abstraction. The field arg names the wire field
// the FE will interpolate into the catalog template.
func writeInvalidID(w http.ResponseWriter, field string) {
	httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidID, map[string]any{"field": field})
}

func writeInvalidDate(w http.ResponseWriter, field string) {
	httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidDate, map[string]any{"field": field})
}

func parseIDParam(r *http.Request, name string) (uuid.UUID, error) {
	return uuid.Parse(chi.URLParam(r, name))
}

func parseOptionalDate(s *string) (*time.Time, bool) {
	if s == nil || *s == "" {
		return nil, true
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return nil, false
	}
	return &t, true
}

func parseYearMonth(s string) (time.Time, error) {
	if len(s) == 7 {
		return time.Parse("2006-01", s)
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), nil
}

// repository hands httpundo the repo lazily: Mount must stay safe on a nil
// *Handlers, so no field is read until a request arrives.
func (h *Handlers) repository() *repo.LiabilityRepo { return h.repo }

// clock is the same laziness for httpmove's future-month guard.
func (h *Handlers) clock() time.Time { return h.now() }
