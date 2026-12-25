package liabilities_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// Bulk monthly-entry conformance for the Liability group (ADR-0046) — the
// amount-only twin of the Asset tracer's suite (#421), proving the mode
// generalises to liabilities. Raw DB assertions bypass the handler getters so a
// mutation is provable without trusting the same read path that could mask a
// false positive.

func (h *handlerHarness) rawSnapshotCount(t *testing.T, liabilityID uuid.UUID) int {
	t.Helper()
	var n int
	err := h.pool.QueryRowContext(context.Background(),
		`SELECT count(*) FROM liability_snapshots WHERE liability_id = ?1 AND deleted_at IS NULL`,
		liabilityID).Scan(&n)
	if err != nil {
		t.Fatalf("raw snapshot count: %v", err)
	}
	return n
}

// rawSnapshotCountForMonth scopes the count to one month. Needed wherever the
// position under test has been terminated: a terminal flip legitimately writes
// its own 0-value close snapshot at the termination month (ADR-0052), so a
// whole-position count can no longer distinguish "the bulk save wrote nothing".
func (h *handlerHarness) rawSnapshotCountForMonth(t *testing.T, liabilityID uuid.UUID, yearMonth string) int {
	t.Helper()
	var n int
	err := h.pool.QueryRowContext(context.Background(),
		`SELECT count(*) FROM liability_snapshots
		 WHERE liability_id = ?1 AND year_month = ?2 AND deleted_at IS NULL`,
		liabilityID, yearMonth+"-01").Scan(&n)
	if err != nil {
		t.Fatalf("raw snapshot count for month: %v", err)
	}
	return n
}

func (h *handlerHarness) rawSnapshotAmount(t *testing.T, liabilityID uuid.UUID, yearMonth string) decimal.Decimal {
	t.Helper()
	var amt scaled.Num4
	err := h.pool.QueryRowContext(context.Background(),
		`SELECT amount FROM liability_snapshots
		 WHERE liability_id = ?1 AND year_month = ?2 AND deleted_at IS NULL`,
		liabilityID, yearMonth+"-01").Scan(&amt)
	if err != nil {
		t.Fatalf("raw snapshot amount: %v", err)
	}
	return amt.Decimal
}

func (h *handlerHarness) bulkSave(t *testing.T, yearMonth string, rows []map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, "POST", "/liabilities/snapshots/bulk", map[string]any{
		"year_month": yearMonth,
		"as_of_date": yearMonth + "-28",
		"rows":       rows,
	})
}

type bulkErrRow struct {
	LiabilityID string `json:"liability_id"`
	Code        string `json:"code"`
}

type bulkErrBody struct {
	Errors []bulkErrRow `json:"errors"`
}

// covers: INV-SNAPSHOTS-06
func TestLiabilitySnapshotHandlers_Bulk(t *testing.T) {
	t.Run("T1 one dirty row writes one snapshot", func(t *testing.T) {
		h := newHarness(t)
		l := h.createLiability(t, "Bulk tracer", "personal")

		rec := h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": l.ID.String(), "amount": "5000000", "currency": "IDR"},
		})
		requireStatus(t, rec, http.StatusOK)

		if got := h.rawSnapshotCount(t, l.ID); got != 1 {
			t.Errorf("want 1 snapshot written, got %d", got)
		}
	})

	t.Run("T2 re-entering a month upserts, no duplicate", func(t *testing.T) {
		h := newHarness(t)
		l := h.createLiability(t, "Bulk reentry", "institutional")

		requireStatus(t, h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": l.ID.String(), "amount": "1000000", "currency": "IDR"},
		}), http.StatusOK)
		requireStatus(t, h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": l.ID.String(), "amount": "7000000", "currency": "IDR"},
		}), http.StatusOK)

		if got := h.rawSnapshotCount(t, l.ID); got != 1 {
			t.Fatalf("want 1 snapshot after re-entry, got %d", got)
		}
		if got := h.rawSnapshotAmount(t, l.ID, "2026-05"); !decimal.NewFromInt(7000000).Equal(got) {
			t.Errorf("want upserted amount 7000000, got %s", got.String())
		}
	})

	t.Run("T3 one ineligible row aborts the whole batch with a per-row error", func(t *testing.T) {
		h := newHarness(t)
		good := h.createLiability(t, "Good row", "personal")
		bad := uuid.New() // never created — not owned by this household

		rec := h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": good.ID.String(), "amount": "1000000", "currency": "IDR"},
			{"liability_id": bad.String(), "amount": "2000000", "currency": "IDR"},
		})
		requireStatus(t, rec, http.StatusUnprocessableEntity)

		// Atomicity: the valid row must not have been written either.
		if got := h.rawSnapshotCount(t, good.ID); got != 0 {
			t.Errorf("a batch with any bad row must write nothing; wrote %d", got)
		}

		body := decodeBody[bulkErrBody](t, rec)
		if len(body.Errors) != 1 {
			t.Fatalf("want 1 per-row error, got %d", len(body.Errors))
		}
		if body.Errors[0].LiabilityID != bad.String() {
			t.Errorf("per-row error should key the bad liability %s, got %s", bad, body.Errors[0].LiabilityID)
		}
	})

	t.Run("T4 a liability terminated before the target month is ineligible", func(t *testing.T) {
		h := newHarness(t)
		closed := h.createLiability(t, "Paid off in April", "personal")

		requireStatus(t, h.do(t, "PATCH", "/liabilities/"+closed.ID.String()+"/lifecycle",
			map[string]any{"status": "paid_off", "terminated_at": "2026-04-30"}), http.StatusOK)

		rec := h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": closed.ID.String(), "amount": "1000000", "currency": "IDR"},
		})
		requireStatus(t, rec, http.StatusUnprocessableEntity)
		if got := h.rawSnapshotCountForMonth(t, closed.ID, "2026-05"); got != 0 {
			t.Errorf("terminated-before-month liability must not be written; wrote %d", got)
		}
	})

	t.Run("T4b a liability terminated in the target month is still eligible", func(t *testing.T) {
		h := newHarness(t)
		l := h.createLiability(t, "Paid off in May", "personal")

		requireStatus(t, h.do(t, "PATCH", "/liabilities/"+l.ID.String()+"/lifecycle",
			map[string]any{"status": "paid_off", "terminated_at": "2026-05-15"}), http.StatusOK)

		requireStatus(t, h.bulkSave(t, "2026-05", []map[string]any{
			{"liability_id": l.ID.String(), "amount": "1000000", "currency": "IDR"},
		}), http.StatusOK)
		if got := h.rawSnapshotCount(t, l.ID); got != 1 {
			t.Errorf("liability terminated in the target month should accept the snapshot; wrote %d", got)
		}
	})

	t.Run("T6 an empty batch writes nothing", func(t *testing.T) {
		h := newHarness(t)
		requireStatus(t, h.bulkSave(t, "2026-05", []map[string]any{}), http.StatusOK)
	})
}

// covers: INV-SNAPSHOTS-06
func TestLiabilitySnapshotHandlers_BulkValidation(t *testing.T) {
	h := newHarness(t)
	l := h.createLiability(t, "Validation parent", "personal")
	goodRow := []map[string]any{{"liability_id": l.ID.String(), "amount": "1000", "currency": "IDR"}}

	// fakeNow = 2030-01-01 UTC; 2030-02 is a future month and 2030-01-03 is more
	// than the one-civil-day tz tolerance past today (#426), so both 400.
	cases := []struct {
		name string
		body any
		want int
	}{
		{"malformed JSON", "{not json", http.StatusBadRequest},
		{"missing year_month", map[string]any{"rows": goodRow}, http.StatusBadRequest},
		{"unparseable year_month", map[string]any{"year_month": "May 2026", "rows": goodRow}, http.StatusBadRequest},
		{"future year_month", map[string]any{"year_month": "2030-02", "rows": goodRow}, http.StatusBadRequest},
		{"bad as_of_date format", map[string]any{"year_month": "2026-05", "as_of_date": "05/31/2026", "rows": goodRow}, http.StatusBadRequest},
		{"future as_of_date", map[string]any{"year_month": "2030-01", "as_of_date": "2030-01-03", "rows": goodRow}, http.StatusBadRequest},
		{"row missing currency", map[string]any{"year_month": "2026-05", "rows": []map[string]any{{"liability_id": l.ID.String(), "amount": "1000"}}}, http.StatusBadRequest},
		{"row bad uuid shape", map[string]any{"year_month": "2026-05", "rows": []map[string]any{{"liability_id": "not-a-uuid", "amount": "1000", "currency": "IDR"}}}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireStatus(t, h.do(t, "POST", "/liabilities/snapshots/bulk", tc.body), tc.want)
		})
	}

	t.Run("entry list rejects a bad year_month", func(t *testing.T) {
		requireStatus(t, h.do(t, "GET", "/liabilities/snapshots/entry?year_month=nope", nil), http.StatusBadRequest)
	})
	t.Run("entry list rejects a future year_month", func(t *testing.T) {
		requireStatus(t, h.do(t, "GET", "/liabilities/snapshots/entry?year_month=2030-02", nil), http.StatusBadRequest)
	})
}

type entryRow struct {
	LiabilityID   string  `json:"liability_id"`
	DisplayName   string  `json:"display_name"`
	Currency      string  `json:"currency"`
	Subtype       string  `json:"subtype"`
	PrefillAmount *string `json:"prefill_amount"`
	CarriedFrom   *string `json:"carried_from"`
}

type entryBody struct {
	Rows []entryRow `json:"rows"`
}

// covers: INV-SNAPSHOTS-07
func TestLiabilitySnapshotHandlers_EntryList(t *testing.T) {
	h := newHarness(t)
	withHist := h.createLiability(t, "Has history", "personal")
	fresh := h.createLiability(t, "No history", "institutional")
	closedEarly := h.createLiability(t, "Paid off in March", "personal")

	requireStatus(t, h.bulkSave(t, "2026-04", []map[string]any{
		{"liability_id": withHist.ID.String(), "amount": "1234", "currency": "IDR"},
	}), http.StatusOK)
	requireStatus(t, h.do(t, "PATCH", "/liabilities/"+closedEarly.ID.String()+"/lifecycle",
		map[string]any{"status": "paid_off", "terminated_at": "2026-03-31"}), http.StatusOK)

	rec := h.do(t, "GET", "/liabilities/snapshots/entry?year_month=2026-05", nil)
	requireStatus(t, rec, http.StatusOK)
	body := decodeBody[entryBody](t, rec)

	rows := make(map[string]entryRow, len(body.Rows))
	for _, r := range body.Rows {
		rows[r.LiabilityID] = r
	}

	if _, ok := rows[closedEarly.ID.String()]; ok {
		t.Errorf("liability terminated before the target month must not appear in the entry list")
	}
	hist, ok := rows[withHist.ID.String()]
	if !ok {
		t.Fatalf("liability with history missing from entry list")
	}
	if hist.PrefillAmount == nil || *hist.PrefillAmount != "1234" {
		t.Errorf("prefill should carry the April value 1234, got %v", hist.PrefillAmount)
	}
	if hist.CarriedFrom == nil || *hist.CarriedFrom != "2026-04" {
		t.Errorf("carried_from should be 2026-04, got %v", hist.CarriedFrom)
	}
	if hist.Currency != "IDR" {
		t.Errorf("currency should be the liability's native IDR, got %s", hist.Currency)
	}
	if hist.Subtype != "personal" {
		t.Errorf("subtype should carry the liability subtype personal, got %q", hist.Subtype)
	}
	fr, ok := rows[fresh.ID.String()]
	if !ok {
		t.Fatalf("fresh liability missing from entry list")
	}
	if fr.PrefillAmount != nil || fr.CarriedFrom != nil {
		t.Errorf("liability with no history should have null prefill, got %v / %v", fr.PrefillAmount, fr.CarriedFrom)
	}
}

// covers: INV-SNAPSHOTS-07
func TestLiabilitySnapshotHandlers_EntryList_SoleOwner(t *testing.T) {
	h := newHarness(t)
	rec := h.do(t, "POST", "/liabilities", map[string]any{
		"display_name":       "Alice's private loan",
		"subtype":            "personal",
		"ownership_type":     "sole",
		"sole_owner_user_id": h.user.ID.String(),
		"native_currency":    "IDR",
		"counterparty_name":  "Bank",
	})
	requireStatus(t, rec, http.StatusCreated)

	got := h.do(t, "GET", "/liabilities/snapshots/entry?year_month=2026-05", nil)
	requireStatus(t, got, http.StatusOK)
	body := decodeBody[struct {
		Rows []struct {
			SoleOwnerUserID *string `json:"sole_owner_user_id"`
		} `json:"rows"`
	}](t, got)

	if len(body.Rows) != 1 {
		t.Fatalf("want 1 entry row for the sole liability, got %d", len(body.Rows))
	}
	if body.Rows[0].SoleOwnerUserID == nil || *body.Rows[0].SoleOwnerUserID != h.user.ID.String() {
		t.Errorf("sole-owned liability entry row: want sole_owner_user_id %s, got %v", h.user.ID, body.Rows[0].SoleOwnerUserID)
	}
}
