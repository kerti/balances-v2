package investments

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/dateguard"
	"github.com/kerti/balances-v2/backend/internal/httperr"
	"github.com/kerti/balances-v2/backend/internal/repo"
)

type createBondReq struct {
	DisplayName     string     `json:"display_name"       validate:"required"`
	Description     *string    `json:"description"`
	OwnershipType   string     `json:"ownership_type"     validate:"required,oneof=sole joint"`
	SoleOwnerUserID *uuid.UUID `json:"sole_owner_user_id" validate:"required_if=OwnershipType sole"`
	NativeCurrency  string     `json:"native_currency"    validate:"required,iso4217"`
	RiskProfile     string     `json:"risk_profile"       validate:"required,oneof=low medium high"`
	BondType        string     `json:"bond_type"          validate:"required,oneof=govt_primary secondary_market"`
	SeriesCode      *string    `json:"series_code"`
	Issuer          string     `json:"issuer"             validate:"required"`
	// FaceValue + PlacementDate seed the placement Buy for a govt_primary bond
	// (issue #27); secondary_market bonds omit them and record the real Buy
	// themselves. Required only for govt_primary.
	FaceValue         *decimal.Decimal `json:"face_value"         validate:"required_if=BondType govt_primary,omitempty,money"`
	PlacementDate     string           `json:"placement_date"     validate:"required_if=BondType govt_primary"`
	CouponRate        *decimal.Decimal `json:"coupon_rate"         validate:"required,dec8"`
	CouponFrequency   string           `json:"coupon_frequency"    validate:"required,oneof=monthly quarterly semi_annual annual"`
	CouponDisposition string           `json:"coupon_disposition"  validate:"omitempty,oneof=pays_out accrues"`
	MaturityDate      string           `json:"maturity_date"       validate:"required"`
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

type updateBondReq struct {
	DisplayName       string           `json:"display_name"       validate:"required"`
	Description       *string          `json:"description"`
	OwnershipType     string           `json:"ownership_type"     validate:"required,oneof=sole joint"`
	SoleOwnerUserID   *uuid.UUID       `json:"sole_owner_user_id" validate:"required_if=OwnershipType sole"`
	RiskProfile       string           `json:"risk_profile"       validate:"required,oneof=low medium high"`
	BondType          string           `json:"bond_type"          validate:"required,oneof=govt_primary secondary_market"`
	SeriesCode        *string          `json:"series_code"`
	Issuer            string           `json:"issuer"             validate:"required"`
	CouponRate        *decimal.Decimal `json:"coupon_rate"         validate:"required,dec8"`
	CouponFrequency   string           `json:"coupon_frequency"    validate:"required,oneof=monthly quarterly semi_annual annual"`
	CouponDisposition string           `json:"coupon_disposition"  validate:"omitempty,oneof=pays_out accrues"`
	MaturityDate      string           `json:"maturity_date"       validate:"required"`
	// EntryType re-declares where the Position came from. Absent (null) leaves the
	// existing declaration alone rather than resetting it to `acquired` — silently
	// undoing a `newly_tracked` declaration is the residual ADR-0053 warns about.
	EntryType *string `json:"entry_type" validate:"omitempty,oneof=acquired newly_tracked"`
	// TagID re-tags the Position in the same transaction. Absent leaves the Tag
	// unchanged; null clears it; a uuid assigns it (a Tag of the caller's
	// household, else 404). Our dialogs always send it (issue #839).
	TagID repo.TagChange `json:"tag_id"`
}

func (h *Handlers) handleCreateBond(w http.ResponseWriter, r *http.Request) {
	var req createBondReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}
	maturity, err := time.Parse("2006-01-02", req.MaturityDate)
	if err != nil {
		writeInvalidDate(w, "maturity_date")
		return
	}
	// PlacementDate is required only for govt_primary (validated above); parse it
	// when present so it can seed the placement Buy (issue #27).
	var placement *time.Time
	if req.PlacementDate != "" {
		p, err := time.Parse("2006-01-02", req.PlacementDate)
		if err != nil {
			writeInvalidDate(w, "placement_date")
			return
		}
		// The placement seeds a real Buy, so it is held to the same not-future rule
		// as any other transaction date (#574, INV-SNAPSHOTS-05).
		if dateguard.IsFuture(p, h.now()) {
			httperr.Write(w, http.StatusBadRequest, httperr.CodeTransactionFutureDate, nil)
			return
		}
		placement = &p
	}

	b, err := h.repo.CreateBond(r.Context(), repo.CreateBondParams{
		DisplayName:       req.DisplayName,
		Description:       req.Description,
		OwnershipType:     req.OwnershipType,
		SoleOwnerUserID:   req.SoleOwnerUserID,
		NativeCurrency:    req.NativeCurrency,
		RiskProfile:       req.RiskProfile,
		BondType:          req.BondType,
		SeriesCode:        req.SeriesCode,
		Issuer:            req.Issuer,
		FaceValue:         req.FaceValue,
		PlacementDate:     placement,
		CouponRate:        *req.CouponRate,
		CouponFrequency:   req.CouponFrequency,
		CouponDisposition: req.CouponDisposition,
		MaturityDate:      maturity,
		EntryType:         req.EntryType,
		TagID:             req.TagID.ID,
	})
	if err != nil {
		httperr.WriteRepo(w, "create bond", err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (h *Handlers) handleListBonds(w http.ResponseWriter, r *http.Request) {
	list, err := h.repo.ListBonds(r.Context())
	if err != nil {
		httperr.WriteRepo(w, "list bonds", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *Handlers) handleGetBond(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	b, err := h.repo.GetBond(r.Context(), id)
	if err != nil {
		httperr.WriteRepo(w, "get bond", err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *Handlers) handleUpdateBond(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	var req updateBondReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httperr.Write(w, http.StatusBadRequest, httperr.CodeInvalidJSONBody, nil)
		return
	}
	if err := h.validate.Struct(&req); err != nil {
		httperr.WriteValidation(w, err)
		return
	}
	maturity, err := time.Parse("2006-01-02", req.MaturityDate)
	if err != nil {
		writeInvalidDate(w, "maturity_date")
		return
	}

	b, err := h.repo.UpdateBond(r.Context(), id, repo.UpdateBondParams{
		DisplayName:       req.DisplayName,
		Description:       req.Description,
		OwnershipType:     req.OwnershipType,
		SoleOwnerUserID:   req.SoleOwnerUserID,
		RiskProfile:       req.RiskProfile,
		BondType:          req.BondType,
		SeriesCode:        req.SeriesCode,
		Issuer:            req.Issuer,
		CouponRate:        *req.CouponRate,
		CouponFrequency:   req.CouponFrequency,
		CouponDisposition: req.CouponDisposition,
		MaturityDate:      maturity,
		EntryType:         req.EntryType,
		Tag:               req.TagID,
	})
	if err != nil {
		httperr.WriteRepo(w, "update bond", err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *Handlers) handleDeleteBond(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeInvalidID(w, "id")
		return
	}
	if err := h.repo.DeleteBond(r.Context(), id); err != nil {
		httperr.WriteRepo(w, "delete bond", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
