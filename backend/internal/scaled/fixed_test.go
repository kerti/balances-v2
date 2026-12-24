package scaled_test

import (
	"errors"
	"math"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/scaled"
)

func dec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

// A decimal goes to the stored integer and back unchanged, compared exactly
// (String(), never a float), for the zero, negative and boundary values of each
// scale.
//
// covers: INV-CONTRACT-07
func TestFixed_roundTrip(t *testing.T) {
	cases4 := []struct {
		in     string
		stored int64
	}{
		{"0", 0},
		{"0.0001", 1},
		{"-0.0001", -1},
		{"1", 10000},
		{"-1.5", -15000},
		{"123456789012.3456", 1234567890123456},
		{"-999999999999.9999", -9999999999999999},
		{"922337203685477.5807", math.MaxInt64},
		{"-922337203685477.5808", math.MinInt64},
	}
	for _, c := range cases4 {
		t.Run("scale4 "+c.in, func(t *testing.T) {
			f, err := scaled.NewFixed4(dec(t, c.in))
			if err != nil {
				t.Fatalf("NewFixed4: %v", err)
			}
			if int64(f) != c.stored {
				t.Errorf("stored: want %d, got %d", c.stored, int64(f))
			}
			if got, want := f.Decimal().String(), dec(t, c.in).String(); got != want {
				t.Errorf("back: want %s, got %s", want, got)
			}
			exact, err := scaled.ExactFixed4(dec(t, c.in))
			if err != nil || exact != f {
				t.Errorf("ExactFixed4: want %d, nil; got %d, %v", f, exact, err)
			}
		})
	}

	cases8 := []struct {
		in     string
		stored int64
	}{
		{"0", 0},
		{"0.00000001", 1},
		{"-0.00000001", -1},
		{"12.5", 1250000000},
		{"9999999999.99999999", 999999999999999999},
		{"-9999999999.99999999", -999999999999999999},
		{"92233720368.54775807", math.MaxInt64},
		{"-92233720368.54775808", math.MinInt64},
	}
	for _, c := range cases8 {
		t.Run("scale8 "+c.in, func(t *testing.T) {
			f, err := scaled.NewFixed8(dec(t, c.in))
			if err != nil {
				t.Fatalf("NewFixed8: %v", err)
			}
			if int64(f) != c.stored {
				t.Errorf("stored: want %d, got %d", c.stored, int64(f))
			}
			if got, want := f.Decimal().String(), dec(t, c.in).String(); got != want {
				t.Errorf("back: want %s, got %s", want, got)
			}
		})
	}
}

// Quantising is half away from zero (what NUMERIC did), for both signs and at
// the carry into the integer part.
//
// covers: INV-CONTRACT-07
func TestFixed_halfAwayFromZero(t *testing.T) {
	cases4 := map[string]int64{
		"0.00004":  0,
		"0.00005":  1,
		"-0.00004": 0,
		"-0.00005": -1,
		"0.00015":  2,
		"-0.00015": -2,
		"0.99995":  10000,
		"-0.99995": -10000,
		"2.5":      25000,
		// More digits than the scale, all of them dropped.
		"0.000049999999999": 0,
	}
	for in, want := range cases4 {
		f, err := scaled.NewFixed4(dec(t, in))
		if err != nil {
			t.Errorf("NewFixed4(%s): %v", in, err)
			continue
		}
		if int64(f) != want {
			t.Errorf("NewFixed4(%s): want %d, got %d", in, want, int64(f))
		}
	}
	cases8 := map[string]int64{
		"0.000000004":  0,
		"0.000000005":  1,
		"-0.000000005": -1,
		"1.000000015":  100000002,
	}
	for in, want := range cases8 {
		f, err := scaled.NewFixed8(dec(t, in))
		if err != nil {
			t.Errorf("NewFixed8(%s): %v", in, err)
			continue
		}
		if int64(f) != want {
			t.Errorf("NewFixed8(%s): want %d, got %d", in, want, int64(f))
		}
	}
}

// The exact constructors refuse a digit past the scale instead of rounding it,
// and a trailing zero past the scale is not a digit.
//
// covers: INV-CONTRACT-07
func TestFixed_exactRefusesPastTheScale(t *testing.T) {
	for _, in := range []string{"0.00001", "-0.00001", "1.00005", "0.000049999"} {
		if _, err := scaled.ExactFixed4(dec(t, in)); !errors.Is(err, scaled.ErrScale) {
			t.Errorf("ExactFixed4(%s): want ErrScale, got %v", in, err)
		}
	}
	for _, in := range []string{"0.000000001", "-0.000000001", "1.000000005"} {
		if _, err := scaled.ExactFixed8(dec(t, in)); !errors.Is(err, scaled.ErrScale) {
			t.Errorf("ExactFixed8(%s): want ErrScale, got %v", in, err)
		}
	}
	for _, in := range []string{"1.00000", "1.0000000000", "12.3400", "0E-20", "1E+3"} {
		if _, err := scaled.ExactFixed4(dec(t, in)); err != nil {
			t.Errorf("ExactFixed4(%s): trailing zeros are not extra decimals, got %v", in, err)
		}
	}
}

// One past int64 is refused, never wrapped, at either end and either scale.
//
// covers: INV-CONTRACT-07
func TestFixed_refusesWhatDoesNotFitInt64(t *testing.T) {
	for _, in := range []string{
		"922337203685477.5808",
		"-922337203685477.5809",
		"922337203685478",
		"1000000000000000",
		"1E+30",
		// Rounds up into the first value that does not fit.
		"922337203685477.58075",
	} {
		if _, err := scaled.NewFixed4(dec(t, in)); !errors.Is(err, scaled.ErrOutOfRange) {
			t.Errorf("NewFixed4(%s): want ErrOutOfRange, got %v", in, err)
		}
	}
	for _, in := range []string{
		"92233720368.54775808",
		"-92233720368.54775809",
		"92233720369",
		"1E+30",
	} {
		if _, err := scaled.NewFixed8(dec(t, in)); !errors.Is(err, scaled.ErrOutOfRange) {
			t.Errorf("NewFixed8(%s): want ErrOutOfRange, got %v", in, err)
		}
	}
}

// An absurd exponent must not allocate a number of that size: the conversion
// answers before it does any big arithmetic.
//
// covers: INV-CONTRACT-07
func TestFixed_absurdExponentsAreCheap(t *testing.T) {
	// Built with New, not parsed: the parser already refuses an exponent past 10000.
	if _, err := scaled.NewFixed4(decimal.New(1, 2000000000)); !errors.Is(err, scaled.ErrOutOfRange) {
		t.Errorf("1E+2000000000: want ErrOutOfRange, got %v", err)
	}
	f, err := scaled.NewFixed4(decimal.New(1, -2000000000))
	if err != nil || f != 0 {
		t.Errorf("1E-2000000000 rounds to zero: got %d, %v", f, err)
	}
	if _, err := scaled.ExactFixed4(decimal.New(1, -2000000000)); !errors.Is(err, scaled.ErrScale) {
		t.Errorf("exact 1E-2000000000: want ErrScale, got %v", err)
	}
	zero, err := scaled.ExactFixed4(decimal.New(0, -2000000000))
	if err != nil || zero != 0 {
		t.Errorf("a zero with a tiny exponent is zero: got %d, %v", zero, err)
	}
}
