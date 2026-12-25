package assets_test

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
func TestAssetHandlers_ValueOutOfRange(t *testing.T) {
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

	t.Run("a snapshot amount past 12 integer digits", func(t *testing.T) {
		parent := h.createBankAccount(t, "Overflow")
		path := "/assets/" + parent.Asset.ID.String() + "/snapshots"
		snap := func(amount string) map[string]any {
			return map[string]any{"year_month": "2026-05", "amount": amount, "currency": "IDR"}
		}
		for _, amount := range []string{"1000000000000", "-1000000000000", "12345678901234.5"} {
			requireOutOfRange(t, "POST", path, snap(amount))
		}
		if n := count(t, `SELECT COUNT(*) FROM asset_snapshots`); n != 0 {
			t.Errorf("snapshots stored: want 0, got %d", n)
		}
		requireStatus(t, h.do(t, "POST", path, snap("999999999999.9999")), http.StatusCreated)
		if n := count(t, `SELECT COUNT(*) FROM asset_snapshots`); n != 1 {
			t.Errorf("boundary snapshot stored: want 1, got %d", n)
		}
	})

	t.Run("a property's cost and appreciation rate", func(t *testing.T) {
		prop := func(cost, rate string) map[string]any {
			return map[string]any{
				"display_name": "Overflow home", "ownership_type": "joint", "native_currency": "IDR",
				"property_type": "house", "acquisition_cost": cost, "annual_appreciation_rate": rate,
			}
		}
		requireOutOfRange(t, "POST", "/properties", prop("1000000000000", "2.5"))
		requireOutOfRange(t, "POST", "/properties", prop("1", "10000000000"))
		requireOutOfRange(t, "POST", "/properties", prop("1", "-10000000000"))
		requireStatus(t, h.do(t, "POST", "/properties", prop("999999999999.9999", "-9999999999.99999999")), http.StatusCreated)
	})

}
