package repo

import (
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

// TestReportInputWatermark_LargestIgnoringNulls: the staleness watermark is the
// largest of the twelve per-input maxima, taken in Go because SQLite's
// multi-argument max() returns NULL when any operand is NULL where Postgres'
// GREATEST skips them (ADR-0060 R5). An input with no rows reads as NULL, so
// every case below leaves most operands NULL; the epoch stands in when all are.
//
// covers: INV-STALENESS-01
func TestReportInputWatermark_LargestIgnoringNulls(t *testing.T) {
	// The query hands each maximum back as the stored text; '' is no rows.
	text := func(t time.Time) string { return dbtime.NewInstant(t).Truncated().Time.Format(dbtime.InstantLayout) }
	at := func(day int) time.Time { return time.Date(2026, time.March, day, 9, 0, 0, 0, time.UTC) }

	cases := []struct {
		name string
		row  db.MaxReportInputUpdatedAtRow
		want time.Time
	}{
		{"every input empty is the epoch", db.MaxReportInputUpdatedAtRow{}, time.Unix(0, 0).UTC()},
		{"one input alone", db.MaxReportInputUpdatedAtRow{FxRatesAt: text(at(5))}, at(5)},
		{"nulls on both sides of the largest are ignored", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: text(at(2)),
			IncomeAt:         text(at(9)),
			HouseholdsAt:     text(at(4)),
		}, at(9)},
		{"the first operand can be the largest", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: text(at(20)),
			HouseholdsAt:     text(at(1)),
		}, at(20)},
		{"the last operand can be the largest", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: text(at(1)),
			HouseholdsAt:     text(at(20)),
		}, at(20)},
		{"every operand is read", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: text(at(1)), LiabilitySnapshotsAt: text(at(2)), ReceivableSnapshotsAt: text(at(3)),
			InvestmentSnapshotsAt: text(at(4)), IncomeAt: text(at(5)), InvestmentTransactionsAt: text(at(6)),
			FxRatesAt: text(at(7)), AssetsAt: text(at(8)), LiabilitiesAt: text(at(9)),
			ReceivablesAt: text(at(10)), InvestmentsAt: text(at(11)), HouseholdsAt: text(at(12)),
		}, at(12)},
		{"equal operands", db.MaxReportInputUpdatedAtRow{AssetsAt: text(at(3)), LiabilitiesAt: text(at(3))}, at(3)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := reportInputWatermark(c.row)
			if err != nil {
				t.Fatalf("reportInputWatermark: %v", err)
			}
			if !got.Valid || !got.Time.Equal(c.want) {
				t.Errorf("reportInputWatermark = %v (valid %v), want %v", got.Time, got.Valid, c.want)
			}
		})
	}
}
