package httperr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/errs"
)

// covers: INV-CONTRACT-03
func TestWrite_envelope(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, http.StatusBadRequest, CodeInvalidID, map[string]any{"field": "snapshot_id"})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: want 400, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type: want application/json, got %q", got)
	}
	var env Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v (body=%q)", err, rec.Body.String())
	}
	if env.Code != CodeInvalidID {
		t.Errorf("code: want %s, got %s", CodeInvalidID, env.Code)
	}
	if env.Args["field"] != "snapshot_id" {
		t.Errorf("args.field: want snapshot_id, got %v", env.Args["field"])
	}
}

// covers: INV-CONTRACT-03
func TestWrite_argsOmittedWhenNil(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, http.StatusNotFound, CodeNotFound, nil)

	// args should be absent from the wire JSON, not present-as-null.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := raw["args"]; ok {
		t.Errorf("args should be omitted when nil; got body %q", rec.Body.String())
	}
}

// covers: INV-CONTRACT-02
func TestWriteRepo_sentinelMapping(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   Code
	}{
		{"NotFound", errs.ErrNotFound, http.StatusNotFound, CodeNotFound},
		{"InvalidLifecycle", errs.ErrInvalidLifecycle, http.StatusBadRequest, CodeInvalidLifecycle},
		{"InvalidSnapshotShape", errs.ErrInvalidSnapshotShape, http.StatusBadRequest, CodeInvalidSnapshotShape},
		{"InvalidTransactionType", errs.ErrInvalidTransactionType, http.StatusBadRequest, CodeInvalidTransactionType},
		{"InvalidTransactionShape", errs.ErrInvalidTransactionShape, http.StatusBadRequest, CodeInvalidTransactionShape},
		{"FxRateExists", errs.ErrFxRateExists, http.StatusConflict, CodeFxRateExists},
		{"InflationRateExists", errs.ErrInflationRateExists, http.StatusConflict, CodeInflationRateExists},
		{"ForeignPositionsExist", errs.ErrForeignPositionsExist, http.StatusConflict, CodeForeignPositionsExist},
		{"PositionNotActive", errs.ErrPositionNotActive, http.StatusConflict, CodePositionNotActive},
		{"TagNameExists", errs.ErrTagNameExists, http.StatusConflict, CodeTagNameExists},
		{"InvalidRolloverLink", errs.ErrInvalidRolloverLink, http.StatusConflict, CodeInvalidRolloverLink},
		{"SnapshotDateOutsideMonth", errs.ErrSnapshotDateOutsideMonth, http.StatusBadRequest, CodeSnapshotDateOutsideMonth},
		{"InvalidDepositTerm", errs.ErrInvalidDepositTerm, http.StatusBadRequest, CodeInvalidDepositTerm},
		{"OutsideDepositTerm", errs.ErrOutsideDepositTerm, http.StatusBadRequest, CodeOutsideDepositTerm},
		{"InvalidBondTerm", errs.ErrInvalidBondTerm, http.StatusBadRequest, CodeInvalidBondTerm},
		{"OutsideBondTerm", errs.ErrOutsideBondTerm, http.StatusBadRequest, CodeOutsideBondTerm},
		{"SnapshotMonthExists", errs.ErrSnapshotMonthExists, http.StatusConflict, CodeSnapshotMonthExists},
		{"SnapshotCloseNotMovable", errs.ErrSnapshotCloseNotMovable, http.StatusConflict, CodeSnapshotCloseNotMovable},
		{"SnapshotMoveSameMonth", errs.ErrSnapshotMoveSameMonth, http.StatusBadRequest, CodeSnapshotMoveSameMonth},
		{"UndoSlotTaken", errs.ErrUndoSlotTaken, http.StatusConflict, CodeUndoSlotTaken},
		{"UndoReplacementChanged", errs.ErrUndoReplacementChanged, http.StatusConflict, CodeUndoReplacementChanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteRepo(rec, "op", tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status: want %d, got %d", tc.status, rec.Code)
			}
			var env Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Code != tc.code {
				t.Errorf("code: want %s, got %s", tc.code, env.Code)
			}
		})
	}
}

// covers: INV-CONTRACT-02
func TestWriteRepo_wrappedSentinel(t *testing.T) {
	// errors.Is must traverse wrapping — the repo layer often returns
	// fmt.Errorf("...: %w", errs.ErrNotFound) and the mapping has to keep
	// working through the wrap.
	wrapped := fmt.Errorf("get receivable %s: %w", "id-here", errs.ErrNotFound)

	rec := httptest.NewRecorder()
	WriteRepo(rec, "get receivable", wrapped)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status: want 404, got %d", rec.Code)
	}
	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Code != CodeNotFound {
		t.Errorf("code: want %s, got %s", CodeNotFound, env.Code)
	}
}

// covers: INV-CONTRACT-01
func TestWriteRepo_unknownErrorMapsToInternal(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteRepo(rec, "op", errors.New("boom"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status: want 500, got %d", rec.Code)
	}
	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Code != CodeInternal {
		t.Errorf("code: want %s, got %s", CodeInternal, env.Code)
	}
	// Args must be absent — we deliberately don't leak the underlying
	// error message to the wire.
	if env.Args != nil {
		t.Errorf("args should be nil for INTERNAL; got %v", env.Args)
	}
}

// covers: INV-CONTRACT-01
func TestWriteRepo_unauthenticatedFallsThrough(t *testing.T) {
	// ErrUnauthenticated is deliberately not mapped — RequireAuth gates
	// every HTTP route, so a repo seeing no user is a server bug. It
	// must surface as 500 INTERNAL, not 401, so we don't paper over the
	// misconfiguration.
	rec := httptest.NewRecorder()
	WriteRepo(rec, "op", errs.ErrUnauthenticated)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status: want 500, got %d", rec.Code)
	}
	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Code != CodeInternal {
		t.Errorf("code: want %s, got %s", CodeInternal, env.Code)
	}
}

type sample struct {
	Amount   string `json:"amount"        validate:"required"`
	Kind     string `json:"kind"          validate:"required,oneof=a b c"`
	Ignored  string `json:"-"             validate:"required"`
	Untagged string `validate:"required"`
}

// covers: INV-CONTRACT-04
func TestWriteValidation_envelopeFromFirstFieldError(t *testing.T) {
	v := NewValidator()
	err := v.Struct(sample{Kind: "a", Ignored: "x", Untagged: "x"}) // Amount empty -> required fires
	if err == nil {
		t.Fatal("expected validation error")
	}

	rec := httptest.NewRecorder()
	WriteValidation(rec, err)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: want 400, got %d", rec.Code)
	}
	var env Envelope
	if jerr := json.Unmarshal(rec.Body.Bytes(), &env); jerr != nil {
		t.Fatalf("decode: %v", jerr)
	}
	if env.Code != CodeValidation {
		t.Errorf("code: want %s, got %s", CodeValidation, env.Code)
	}
	// The JSON-tag-aware validator must report "amount", not "Amount".
	if env.Args["field"] != "amount" {
		t.Errorf("args.field: want amount, got %v", env.Args["field"])
	}
	if env.Args["rule"] != "required" {
		t.Errorf("args.rule: want required, got %v", env.Args["rule"])
	}
}

// covers: INV-CONTRACT-04
func TestWriteValidation_oneofTagSurfaces(t *testing.T) {
	v := NewValidator()
	err := v.Struct(sample{Amount: "1", Kind: "nope", Ignored: "x", Untagged: "x"})

	rec := httptest.NewRecorder()
	WriteValidation(rec, err)

	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Args["field"] != "kind" {
		t.Errorf("args.field: want kind, got %v", env.Args["field"])
	}
	if env.Args["rule"] != "oneof" {
		t.Errorf("args.rule: want oneof, got %v", env.Args["rule"])
	}
}

// covers: INV-CONTRACT-04
func TestWriteValidation_nonValidatorErrorMapsToInternal(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteValidation(rec, errors.New("not a validator error"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status: want 500, got %d", rec.Code)
	}
	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Code != CodeInternal {
		t.Errorf("code: want %s, got %s", CodeInternal, env.Code)
	}
}

// covers: INV-CONTRACT-04
func TestNewValidator_untaggedFieldFallsBackToGoName(t *testing.T) {
	// Fields without a json tag fall back to the validator's default —
	// the Go field name. The internal/* request structs tag every wire
	// field, so this path is a safety net, not a production code path;
	// this test locks the behaviour so a contributor doesn't add an
	// untagged field expecting empty-string and silently leak the Go
	// name to the FE catalog lookup.
	v := NewValidator()
	err := v.Struct(sample{Amount: "1", Kind: "a", Ignored: "x"}) // Untagged empty
	if err == nil {
		t.Fatal("expected validation error")
	}

	rec := httptest.NewRecorder()
	WriteValidation(rec, err)

	var env Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Args["field"] != "Untagged" {
		t.Errorf("args.field: want Untagged, got %v", env.Args["field"])
	}
}

// A value outside its column's range is raised from Go as errs.ErrValueOutOfRange
// and answered 422 VALUE_OUT_OF_RANGE, wrapped or bare, with Args nil and none of
// the error's text on the wire. A database refusal is not read as one: the
// application owns the range (ADR-0060 R1), so a column CHECK that got past the
// Go check is a server bug and answers 500.
//
// covers: INV-CONTRACT-06
func TestWriteRepo_numericOutOfRange(t *testing.T) {
	overflow := fmt.Errorf("%w: 1E+13 is outside money", errs.ErrValueOutOfRange)

	cases := []struct {
		name string
		err  error
	}{
		{"bare", overflow},
		{"wrapped", fmt.Errorf("create investment transaction: %w", overflow)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteRepo(rec, "op", tc.err)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status: want 422, got %d", rec.Code)
			}
			var env Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Code != CodeValueOutOfRange {
				t.Errorf("code: want %s, got %s", CodeValueOutOfRange, env.Code)
			}
			if env.Args != nil {
				t.Errorf("args should be nil; got %v", env.Args)
			}
			if body := rec.Body.String(); strings.Contains(body, "money") || strings.Contains(body, "1E+13") {
				t.Errorf("the error text leaked onto the wire: %s", body)
			}
		})
	}

	t.Run("a range CHECK that got past the Go check is a server error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteRepo(rec, "op", sqliteCoded{code: 275, msg: "CHECK constraint failed: amount BETWEEN -9999999999999999 AND 9999999999999999"})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status: want 500, got %d", rec.Code)
		}
		if body := rec.Body.String(); strings.Contains(body, "BETWEEN") || strings.Contains(body, "amount") {
			t.Errorf("the database message leaked onto the wire: %s", body)
		}
	})

	t.Run("another database error stays INTERNAL", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteRepo(rec, "op", sqliteCoded{code: 1299, msg: "NOT NULL constraint failed: x.y"})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status: want 500, got %d", rec.Code)
		}
	})
}

// sqliteCoded stands in for the driver's error: the extended result code and
// the message, which is all dberr reads.
type sqliteCoded struct {
	code int
	msg  string
}

func (e sqliteCoded) Error() string { return e.msg }
func (e sqliteCoded) Code() int     { return e.code }

type decimalReq struct {
	Amount   *decimal.Decimal `json:"amount"   validate:"required,money"`
	Quantity *decimal.Decimal `json:"quantity" validate:"omitempty,dec8"`
	Purity   *decimal.Decimal `json:"purity"   validate:"omitempty,purity"`
	Currency string           `json:"currency" validate:"required"`
}

func mustDec(s string) *decimal.Decimal {
	d := decimal.RequireFromString(s)
	return &d
}

// The decimal tags (money, dec8, purity) are the application-side range check:
// a value outside its column's range fails validation, WriteValidation answers
// it 422 VALUE_OUT_OF_RANGE (not 400 VALIDATION), and an in-range or absent
// optional value passes. The boundary is exact: 12 integer digits of money, 10
// of a quantity, one past each refused.
//
// covers: INV-CONTRACT-06
func TestWriteValidation_decimalRange(t *testing.T) {
	v := NewValidator()
	ok := func(r decimalReq) decimalReq { r.Currency = "IDR"; return r }

	passing := []decimalReq{
		ok(decimalReq{Amount: mustDec("999999999999.9999")}),
		ok(decimalReq{Amount: mustDec("-999999999999.9999")}),
		ok(decimalReq{Amount: mustDec("0")}),
		ok(decimalReq{Amount: mustDec("1"), Quantity: mustDec("9999999999.99999999")}),
		ok(decimalReq{Amount: mustDec("1"), Quantity: mustDec("-9999999999.99999999")}),
		ok(decimalReq{Amount: mustDec("1"), Purity: mustDec("1")}),
		ok(decimalReq{Amount: mustDec("1"), Purity: mustDec("0.0001")}),
	}
	for i, r := range passing {
		if err := v.Struct(&r); err != nil {
			t.Errorf("passing[%d]: want accepted, got %v", i, err)
		}
	}

	failing := []struct {
		name  string
		req   decimalReq
		field string
	}{
		{"money 13 digits", ok(decimalReq{Amount: mustDec("1000000000000")}), "amount"},
		{"money -13 digits", ok(decimalReq{Amount: mustDec("-1000000000000")}), "amount"},
		{"money between the cap and the old 16-digit column", ok(decimalReq{Amount: mustDec("12345678901234.5")}), "amount"},
		{"money rounds past the cap", ok(decimalReq{Amount: mustDec("999999999999.99995")}), "amount"},
		{"quantity 11 digits", ok(decimalReq{Amount: mustDec("1"), Quantity: mustDec("10000000000")}), "quantity"},
		{"purity above one", ok(decimalReq{Amount: mustDec("1"), Purity: mustDec("1.0001")}), "purity"},
		{"purity zero", ok(decimalReq{Amount: mustDec("1"), Purity: mustDec("0")}), "purity"},
	}
	for _, tc := range failing {
		t.Run(tc.name, func(t *testing.T) {
			err := v.Struct(&tc.req)
			if err == nil {
				t.Fatal("want a validation error")
			}
			rec := httptest.NewRecorder()
			WriteValidation(rec, err)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status: want 422, got %d (%s)", rec.Code, rec.Body.String())
			}
			var env Envelope
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if env.Code != CodeValueOutOfRange {
				t.Errorf("code: want %s, got %s", CodeValueOutOfRange, env.Code)
			}
			if env.Args != nil {
				t.Errorf("args should be nil, got %v", env.Args)
			}
		})
	}

	t.Run("a missing required amount is still a 400 VALIDATION", func(t *testing.T) {
		err := v.Struct(&decimalReq{Currency: "IDR"})
		rec := httptest.NewRecorder()
		WriteValidation(rec, err)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status: want 400, got %d", rec.Code)
		}
	})
}
