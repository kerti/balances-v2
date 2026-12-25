package liabilities_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/httperr"
)

// A figure outside its column's range is a 422 VALUE_OUT_OF_RANGE raised by the
// application, with nothing stored (ADR-0060 R1). Each refused value is one the
// old Postgres column would have held, so only the request struct's range tag can
// have refused it; the boundary beside it is stored, which keeps the body
// otherwise valid. Counts are read raw.
//
// covers: INV-CONTRACT-06
func TestLiabilityHandlers_ValueOutOfRange(t *testing.T) {
	h := newHarness(t)
	count := func(t *testing.T, query string) int {
		t.Helper()
		var n int
		if err := h.pool.QueryRowContext(context.Background(), query).Scan(&n); err != nil {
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

	t.Run("a principal and an interest rate", func(t *testing.T) {
		liab := func(principal, rate string) map[string]any {
			return map[string]any{
				"display_name": "Overflow loan", "subtype": "personal", "ownership_type": "joint",
				"native_currency": "IDR", "counterparty_name": "Bank", "principal": principal, "interest_rate": rate,
			}
		}
		requireOutOfRange(t, "POST", "/liabilities", liab("1000000000000", "5"))
		requireOutOfRange(t, "POST", "/liabilities", liab("1", "10000000000"))
		if n := count(t, `SELECT COUNT(*) FROM liabilities`); n != 0 {
			t.Errorf("liabilities stored: want 0, got %d", n)
		}
		requireStatus(t, h.do(t, "POST", "/liabilities", liab("999999999999.9999", "9999999999.99999999")), http.StatusCreated)
	})

	t.Run("a snapshot amount", func(t *testing.T) {
		parent := h.createLiability(t, "Overflow snapshot", "personal")
		path := "/liabilities/" + parent.ID.String() + "/snapshots"
		body := map[string]any{"year_month": "2026-05", "amount": "1000000000000", "currency": "IDR"}
		requireOutOfRange(t, "POST", path, body)
		if n := count(t, `SELECT COUNT(*) FROM liability_snapshots`); n != 0 {
			t.Errorf("snapshots stored: want 0, got %d", n)
		}
		body["amount"] = "999999999999.9999"
		requireStatus(t, h.do(t, "POST", path, body), http.StatusCreated)
	})

}
