package repo

import (
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/db"
)

// TestReportInputWatermark_LargestIgnoringNulls: the staleness watermark is the
// largest of the twelve per-input maxima, taken in Go because SQLite's
// multi-argument max() returns NULL when any operand is NULL where Postgres'
// GREATEST skips them (ADR-0060 R5). An input with no rows reads as NULL, so
// every case below leaves most operands NULL; the epoch stands in when all are.
//
// covers: INV-STALENESS-01
func TestReportInputWatermark_LargestIgnoringNulls(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, time.March, day, 9, 0, 0, 0, time.UTC) }

	cases := []struct {
		name string
		row  db.MaxReportInputUpdatedAtRow
		want time.Time
	}{
		{"every input empty is the epoch", db.MaxReportInputUpdatedAtRow{}, time.Unix(0, 0).UTC()},
		{"one input alone", db.MaxReportInputUpdatedAtRow{FxRatesAt: stamp(at(5))}, at(5)},
		{"nulls on both sides of the largest are ignored", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: stamp(at(2)),
			IncomeAt:         stamp(at(9)),
			HouseholdsAt:     stamp(at(4)),
		}, at(9)},
		{"the first operand can be the largest", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: stamp(at(20)),
			HouseholdsAt:     stamp(at(1)),
		}, at(20)},
		{"the last operand can be the largest", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: stamp(at(1)),
			HouseholdsAt:     stamp(at(20)),
		}, at(20)},
		{"every operand is read", db.MaxReportInputUpdatedAtRow{
			AssetSnapshotsAt: stamp(at(1)), LiabilitySnapshotsAt: stamp(at(2)), ReceivableSnapshotsAt: stamp(at(3)),
			InvestmentSnapshotsAt: stamp(at(4)), IncomeAt: stamp(at(5)), InvestmentTransactionsAt: stamp(at(6)),
			FxRatesAt: stamp(at(7)), AssetsAt: stamp(at(8)), LiabilitiesAt: stamp(at(9)),
			ReceivablesAt: stamp(at(10)), InvestmentsAt: stamp(at(11)), HouseholdsAt: stamp(at(12)),
		}, at(12)},
		{"equal operands", db.MaxReportInputUpdatedAtRow{AssetsAt: stamp(at(3)), LiabilitiesAt: stamp(at(3))}, at(3)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := reportInputWatermark(c.row)
			if !got.Valid || !got.Time.Equal(c.want) {
				t.Errorf("reportInputWatermark = %v (valid %v), want %v", got.Time, got.Valid, c.want)
			}
		})
	}
}
