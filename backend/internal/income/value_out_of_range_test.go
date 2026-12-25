package income_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/httperr"
)

// A figure outside its column's range is a 422 VALUE_OUT_OF_RANGE raised by the
// application, with nothing stored (ADR-0060 R1). Each refused value is one the
// old Postgres column would have held, so only the request struct's range tag can
// have refused it; the boundary beside it is stored. Counts are read raw.
//
// covers: INV-CONTRACT-06
func TestIncomeHandlers_ValueOutOfRange(t *testing.T) {
	h := newHarness(t)
	count := func(t *testing.T) int {
		t.Helper()
		var n int
		if err := h.pool.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM income`).Scan(&n); err != nil {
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

	body := func(amount string) map[string]any {
		return map[string]any{
			"date": "2026-05-15", "amount": amount, "currency": "IDR", "category": "salary",
			"ownership_type": "joint", "regularity": "routine",
		}
	}
	for _, amount := range []string{"1000000000000", "12345678901234.5"} {
		requireOutOfRange(t, "POST", "/income", body(amount))
	}
	requireOutOfRange(t, "POST", "/income/bulk", map[string]any{"rows": []map[string]any{body("1"), body("1000000000000")}})
	if n := count(t); n != 0 {
		t.Errorf("income stored: want 0, got %d", n)
	}
	requireStatus(t, h.do(t, "POST", "/income", body("999999999999.9999")), http.StatusCreated)
	if n := count(t); n != 1 {
		t.Errorf("boundary income stored: want 1, got %d", n)
	}
	created := h.createIncome(t, "gift")
	requireOutOfRange(t, "PATCH", "/income/"+created.ID.String(), body("1000000000000"))

}
