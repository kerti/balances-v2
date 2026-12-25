package fxrates_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/httperr"
)

// A figure outside its column's range is a 422 VALUE_OUT_OF_RANGE raised by the
// application, with nothing stored (ADR-0060 R1). Each refused value is one the
// old Postgres column would have held, so only the request struct's range tag can
// have refused it; the boundary beside it is stored. Counts are read raw.
//
// covers: INV-CONTRACT-06
func TestFxRatesHandlers_ValueOutOfRange(t *testing.T) {
	h := newHarness(t)
	count := func(t *testing.T) int {
		t.Helper()
		var n int
		if err := h.pool.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM fx_rates`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	requireOutOfRange := func(t *testing.T, method, path string, body map[string]any) {
		t.Helper()
		rec := h.do(t, method, path, body)
		requireStatus(t, rec, http.StatusUnprocessableEntity)
		env := decodeBody[httperr.Envelope](t, rec)
		if env.Code != httperr.CodeValueOutOfRange || env.Args != nil {
			t.Errorf("envelope: want bare %s, got %+v", httperr.CodeValueOutOfRange, env)
		}
	}

	body := func(rate string) map[string]any {
		return map[string]any{"year_month": "2026-01", "currency": "USD", "rate": rate}
	}
	requireOutOfRange(t, "POST", "/fx-rates", body("10000000000"))
	requireOutOfRange(t, "POST", "/fx-rates", body("-10000000000"))
	if n := count(t); n != 0 {
		t.Errorf("rates stored: want 0, got %d", n)
	}
	requireStatus(t, h.do(t, "POST", "/fx-rates", body("9999999999.99999999")), http.StatusCreated)

}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(rec.Body).Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}
