package investments_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/httperr"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// A figure outside its column's range is answered by the application, not the
// database (ADR-0060 R1): a 422 VALUE_OUT_OF_RANGE with nothing stored. Every
// refused value below is one the old Postgres column (numeric(20,4), 16 integer
// digits; numeric(20,8), 12) would have held, so the 422 can only have come from
// Go: the request structs' range tags for a direct input, the derivation for a
// quantity x price product whose factors are each inside their caps. Counts are
// read raw (a soft-delete-aware getter could fake "nothing stored").
//
// covers: INV-CONTRACT-06
func TestInvestmentHandlers_ValueOutOfRange(t *testing.T) {
	h := newHarness(t)

	count := func(t *testing.T, query, id string) int {
		t.Helper()
		var n int
		if err := h.pool.QueryRowContext(context.Background(), query, id).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	const txns = `SELECT COUNT(*) FROM investment_transactions WHERE investment_id = ?1`
	const snaps = `SELECT COUNT(*) FROM investment_snapshots WHERE investment_id = ?1`

	requireOutOfRange := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		requireStatus(t, rec, http.StatusUnprocessableEntity)
		env := decodeBody[httperr.Envelope](t, rec)
		if env.Code != httperr.CodeValueOutOfRange {
			t.Errorf("code: want %s, got %s", httperr.CodeValueOutOfRange, env.Code)
		}
		if env.Args != nil {
			t.Errorf("args: want none, got %v", env.Args)
		}
	}
	buy := func(amount, qty, price string) map[string]any {
		return map[string]any{
			"transaction_type": "buy", "transaction_date": "2026-01-01", "currency": "IDR",
			"amount": amount, "quantity": qty, "price_per_unit": price,
		}
	}

	t.Run("a Buy amount past 12 integer digits is 422, even where the old column held it", func(t *testing.T) {
		stock := h.createStock(t, "Overflow buy")
		id := stock.Investment.ID.String()
		for _, amount := range []string{"1000000000000", "-1000000000000", "12345678901234.5", "152415787531954592444.0808"} {
			requireOutOfRange(t, h.do(t, "POST", "/investments/"+id+"/transactions", buy(amount, "1", "1")))
		}
		if n := count(t, txns, id); n != 0 {
			t.Errorf("transactions stored: want 0, got %d", n)
		}
	})

	t.Run("a quantity past 10 integer digits is 422", func(t *testing.T) {
		stock := h.createStock(t, "Overflow quantity")
		id := stock.Investment.ID.String()
		requireOutOfRange(t, h.do(t, "POST", "/investments/"+id+"/transactions", buy("1", "10000000000", "1")))
		if n := count(t, txns, id); n != 0 {
			t.Errorf("transactions stored: want 0, got %d", n)
		}
	})

	t.Run("a price past 12 integer digits is 422", func(t *testing.T) {
		stock := h.createStock(t, "Overflow price")
		id := stock.Investment.ID.String()
		requireOutOfRange(t, h.do(t, "POST", "/investments/"+id+"/transactions", buy("1", "1", "1000000000000")))
		if n := count(t, txns, id); n != 0 {
			t.Errorf("transactions stored: want 0, got %d", n)
		}
	})

	t.Run("the boundary of every column is stored", func(t *testing.T) {
		stock := h.createStock(t, "Boundary buy")
		id := stock.Investment.ID.String()
		rec := h.do(t, "POST", "/investments/"+id+"/transactions",
			buy("999999999999.9999", "9999999999.99999999", "999999999999.9999"))
		requireStatus(t, rec, http.StatusCreated)
		if n := count(t, txns, id); n != 1 {
			t.Errorf("transactions stored: want 1, got %d", n)
		}
	})

	t.Run("a sale whose derived proceeds overflow rolls the whole termination back", func(t *testing.T) {
		stock := h.createStock(t, "Overflow sale")
		id := stock.Investment.ID.String()
		// Each factor is inside its own cap; the product, 10^13, is past the amount
		// column's 12 digits (and inside the old column's 16).
		rec := h.do(t, "PATCH", "/investments/"+id+"/lifecycle", map[string]any{
			"status":        "sold",
			"terminated_at": "2026-05-25",
			"settlement":    map[string]any{"quantity": "100000", "price_per_unit": "100000000"},
		})
		requireOutOfRange(t, rec)
		if n := count(t, txns, id); n != 0 {
			t.Errorf("transactions stored: want 0, got %d", n)
		}
		if n := count(t, `SELECT COUNT(*) FROM investments WHERE id = ?1 AND status = 'active'`, id); n != 1 {
			t.Errorf("the position must still be active after the rollback, got %d active rows", n)
		}
	})

	t.Run("a snapshot whose derived amount overflows is 422 and stores nothing", func(t *testing.T) {
		stock := h.createStock(t, "Overflow snapshot")
		id := stock.Investment.ID.String()
		rec := h.do(t, "POST", "/investments/"+id+"/snapshots", map[string]any{
			"year_month": "2026-05", "amount": "1", "currency": "IDR",
			"quantity": "100000", "price_per_unit": "100000000",
		})
		requireOutOfRange(t, rec)
		if n := count(t, snaps, id); n != 0 {
			t.Errorf("snapshots stored: want 0, got %d", n)
		}
	})

	t.Run("a bulk row whose derived amount overflows is 422 and stores nothing", func(t *testing.T) {
		stock := h.createStock(t, "Overflow bulk")
		id := stock.Investment.ID.String()
		rec := h.bulkSaveInv(t, "2026-05", []map[string]any{
			{"investment_id": id, "quantity": "100000", "price_per_unit": "100000000", "currency": "IDR"},
		})
		requireOutOfRange(t, rec)
		if n := count(t, snaps, id); n != 0 {
			t.Errorf("snapshots stored: want 0, got %d", n)
		}
	})

	t.Run("a bond's face value and coupon rate are range-checked", func(t *testing.T) {
		body := func(face, coupon string) map[string]any {
			return map[string]any{
				"display_name": "Overflow bond", "ownership_type": "joint", "native_currency": "IDR",
				"bond_type": "govt_primary", "issuer": "Govt", "face_value": face, "placement_date": "2025-01-15",
				"coupon_rate": coupon, "coupon_frequency": "monthly", "maturity_date": "2030-01-01", "risk_profile": "medium",
			}
		}
		requireOutOfRange(t, h.do(t, "POST", "/investments/bonds", body("1000000000000", "6.25")))
		requireOutOfRange(t, h.do(t, "POST", "/investments/bonds", body("10000000", "10000000000")))
		requireStatus(t, h.do(t, "POST", "/investments/bonds", body("999999999999.9999", "9999999999.99999999")), http.StatusCreated)
	})

	t.Run("a time deposit's principal and a gold's purity are range-checked", func(t *testing.T) {
		td := func(principal string) map[string]any {
			return map[string]any{
				"display_name": "Overflow TD", "ownership_type": "joint", "native_currency": "IDR",
				"bank_name": "BCA", "principal": principal, "interest_rate": "4.5", "term_months": 12,
				"placement_date": "2026-01-01", "maturity_date": "2027-01-01",
				"rollover_policy": "auto_renew_with_interest", "risk_profile": "medium",
			}
		}
		requireOutOfRange(t, h.do(t, "POST", "/investments/time-deposits", td("1000000000000")))
		requireStatus(t, h.do(t, "POST", "/investments/time-deposits", td("999999999999.9999")), http.StatusCreated)

		gold := func(purity string) map[string]any {
			return map[string]any{
				"display_name": "Purity gold", "ownership_type": "joint", "native_currency": "IDR",
				"form": "bar", "purity": purity, "risk_profile": "medium",
			}
		}
		for _, purity := range []string{"2", "1.0001", "0", "-0.5"} {
			requireOutOfRange(t, h.do(t, "POST", "/investments/golds", gold(purity)))
		}
		requireStatus(t, h.do(t, "POST", "/investments/golds", gold("1")), http.StatusCreated)
	})

	// A time deposit's accrued_interest is derived as Value - principal, so each
	// factor can sit inside 12 digits while the difference needs 13 (opposite
	// signs). The derivation is range-checked where it is made, or slice 6's
	// CHECK would turn it into a 500.
	t.Run("a time deposit's derived accrued interest is range-checked", func(t *testing.T) {
		td := func(name string) (string, string) {
			rec := h.do(t, "POST", "/investments/time-deposits", map[string]any{
				"display_name": name, "ownership_type": "joint", "native_currency": "IDR",
				"bank_name": "BCA", "principal": "999999999999", "interest_rate": "4.5", "term_months": 12,
				"placement_date": "2026-01-01", "maturity_date": "2027-01-01",
				"rollover_policy": "auto_renew_with_interest", "risk_profile": "medium",
			})
			requireStatus(t, rec, http.StatusCreated)
			id := decodeBody[*repo.TimeDeposit](t, rec).Investment.ID.String()
			return id, "/investments/" + id + "/snapshots"
		}
		snap := func(amount string) map[string]any {
			return map[string]any{"year_month": "2026-05", "amount": amount, "currency": "IDR"}
		}

		t.Run("create", func(t *testing.T) {
			id, path := td("Derived accrued create")
			requireOutOfRange(t, h.do(t, "POST", path, snap("-1")))
			if n := count(t, snaps, id); n != 0 {
				t.Errorf("snapshots stored: want 0, got %d", n)
			}
			// Value - principal = -999999999999 - 999999999999 is 13 digits too.
			requireOutOfRange(t, h.do(t, "POST", path, snap("-999999999999")))
			if n := count(t, snaps, id); n != 0 {
				t.Errorf("snapshots stored: want 0, got %d", n)
			}
			// The boundary: the derived interest lands exactly on -999999999999.
			requireStatus(t, h.do(t, "POST", path, snap("0")), http.StatusCreated)
			if n := count(t, snaps, id); n != 1 {
				t.Errorf("snapshots stored: want 1, got %d", n)
			}
		})

		t.Run("update", func(t *testing.T) {
			id, path := td("Derived accrued update")
			created := h.do(t, "POST", path, snap("999999999999"))
			requireStatus(t, created, http.StatusCreated)
			snapID := decodeBody[db.InvestmentSnapshot](t, created).ID.String()
			rec := h.do(t, "PATCH", path+"/"+snapID, map[string]any{"amount": "-1", "currency": "IDR"})
			requireOutOfRange(t, rec)
			var stored scaled.Num4
			if err := h.pool.QueryRowContext(context.Background(),
				`SELECT amount FROM investment_snapshots WHERE investment_id = ?1`, id).Scan(&stored); err != nil {
				t.Fatalf("read amount: %v", err)
			}
			if !stored.Equal(decimal.RequireFromString("999999999999")) {
				t.Errorf("amount after the refused update: want 999999999999, got %s", stored)
			}
		})

		t.Run("bulk", func(t *testing.T) {
			id, _ := td("Derived accrued bulk")
			rec := h.bulkSaveAccrued(t, "2026-05", []map[string]any{
				{"investment_id": id, "amount": "-1", "currency": "IDR"},
			})
			requireOutOfRange(t, rec)
			if n := count(t, snaps, id); n != 0 {
				t.Errorf("snapshots stored: want 0, got %d", n)
			}
			requireStatus(t, h.bulkSaveAccrued(t, "2026-05", []map[string]any{
				{"investment_id": id, "amount": "0", "currency": "IDR"},
			}), http.StatusOK)
		})
	})
}
