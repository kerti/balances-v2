package scaled_test

import (
	"errors"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// Each kind accepts its boundary and refuses boundary-plus-one, both signs, and
// one past the scale on the exact path. The ranges are ADR-0060 R1's table.
//
// covers: INV-CONTRACT-07
func TestKind_rangeBoundaries(t *testing.T) {
	cases := []struct {
		kind     scaled.Kind
		max      string // largest accepted
		over     string // one unit past it
		overExac string // a digit past the scale (inside the range)
	}{
		{scaled.Money, "999999999999.9999", "1000000000000", "1.00001"},
		{scaled.Report, "99999999999999.9999", "100000000000000", "1.00001"},
		{scaled.Dec8, "9999999999.99999999", "10000000000", "1.000000001"},
		{scaled.Inflation, "99999.9999", "100000", "1.00001"},
	}
	for _, c := range cases {
		t.Run(c.kind.Name, func(t *testing.T) {
			for _, sign := range []string{"", "-"} {
				if err := c.kind.Check(dec(t, sign+c.max)); err != nil {
					t.Errorf("%s%s: want accepted, got %v", sign, c.max, err)
				}
				if err := c.kind.Check(dec(t, sign+c.over)); !errors.Is(err, scaled.ErrOutOfRange) {
					t.Errorf("%s%s: want ErrOutOfRange, got %v", sign, c.over, err)
				}
			}
			if err := c.kind.CheckExact(dec(t, c.overExac)); !errors.Is(err, scaled.ErrScale) {
				t.Errorf("%s: want ErrScale, got %v", c.overExac, err)
			}
			if err := c.kind.Check(dec(t, c.overExac)); err != nil {
				t.Errorf("%s: quantising accepts it, got %v", c.overExac, err)
			}
			if err := c.kind.Check(dec(t, "0")); err != nil {
				t.Errorf("zero: %v", err)
			}
		})
	}
}

// Quantising happens before the range test: a value that rounds up into the first
// refused one is refused, not stored as the boundary.
//
// covers: INV-CONTRACT-07
func TestKind_roundingCarriesIntoTheRefusal(t *testing.T) {
	if err := scaled.Money.Check(dec(t, "999999999999.99994")); err != nil {
		t.Errorf("rounds down to the boundary, got %v", err)
	}
	if err := scaled.Money.Check(dec(t, "999999999999.99995")); !errors.Is(err, scaled.ErrOutOfRange) {
		t.Errorf("rounds up to 10^12: want ErrOutOfRange, got %v", err)
	}
	if err := scaled.Money.Check(dec(t, "-999999999999.99995")); !errors.Is(err, scaled.ErrOutOfRange) {
		t.Errorf("negative carry: want ErrOutOfRange, got %v", err)
	}
}

// A percentage rate and a quantity share the 8-decimal kind; money does not.
//
// covers: INV-CONTRACT-07
func TestKind_scalesAreTheColumnsOwn(t *testing.T) {
	if scaled.Money.Scale != 4 || scaled.Report.Scale != 4 || scaled.Inflation.Scale != 4 || scaled.Purity.Scale != 4 {
		t.Errorf("4-decimal kinds drifted: money %d report %d inflation %d purity %d",
			scaled.Money.Scale, scaled.Report.Scale, scaled.Inflation.Scale, scaled.Purity.Scale)
	}
	if scaled.Dec8.Scale != 8 {
		t.Errorf("dec8 scale: want 8, got %d", scaled.Dec8.Scale)
	}
}

// Purity is the one asymmetric range: 0 < x <= 1, stored 1 to 10000.
//
// covers: INV-CONTRACT-07
func TestKind_purity(t *testing.T) {
	for _, ok := range []string{"0.0001", "0.5", "0.9999", "1", "1.0000"} {
		if err := scaled.Purity.Check(dec(t, ok)); err != nil {
			t.Errorf("purity %s: want accepted, got %v", ok, err)
		}
	}
	for _, bad := range []string{"0", "-0.0001", "-1", "1.0001", "2", "100"} {
		if err := scaled.Purity.Check(dec(t, bad)); !errors.Is(err, scaled.ErrOutOfRange) {
			t.Errorf("purity %s: want ErrOutOfRange, got %v", bad, err)
		}
	}
	// 0.00004 quantises to 0, which is outside; 0.99995 quantises to 1, inside.
	if err := scaled.Purity.Check(dec(t, "0.00004")); !errors.Is(err, scaled.ErrOutOfRange) {
		t.Errorf("0.00004: want ErrOutOfRange, got %v", err)
	}
	if err := scaled.Purity.Check(dec(t, "0.99995")); err != nil {
		t.Errorf("0.99995 rounds to 1: %v", err)
	}
	if err := scaled.Purity.CheckExact(dec(t, "0.99995")); !errors.Is(err, scaled.ErrScale) {
		t.Errorf("exact 0.99995: want ErrScale, got %v", err)
	}
}

// The stored integers a column's CHECK will carry (slice 6) are the table's.
//
// covers: INV-CONTRACT-07
func TestKind_storedBounds(t *testing.T) {
	want := map[string][2]int64{
		"money":     {-9999999999999999, 9999999999999999},
		"report":    {-999999999999999999, 999999999999999999},
		"dec8":      {-999999999999999999, 999999999999999999},
		"inflation": {-999999999, 999999999},
		"purity":    {1, 10000},
	}
	for _, k := range []scaled.Kind{scaled.Money, scaled.Report, scaled.Dec8, scaled.Inflation, scaled.Purity} {
		w, ok := want[k.Name]
		if !ok {
			t.Fatalf("no expectation for %s", k.Name)
		}
		if k.Min != w[0] || k.Max != w[1] {
			t.Errorf("%s: want [%d, %d], got [%d, %d]", k.Name, w[0], w[1], k.Min, k.Max)
		}
	}
}
