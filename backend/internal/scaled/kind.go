package scaled

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// Kind is one column's storage contract: its scale and the inclusive range of
// its stored integer. Ranges are written as Min and Max, the bounds a
// `x BETWEEN Min AND Max` CHECK carries (never abs(x) <= n: abs of the smallest
// int64 raises, ADR-0060 R1).
type Kind struct {
	Name     string
	Scale    int32
	Min, Max int64
}

// kind builds a symmetric range of intDigits integer digits at a scale. The
// ADR's 14 digits at scale 4 and 10 at scale 8 both make 10^18 - 1, the widest
// that always fits int64.
func kind(name string, scale int32, intDigits int) Kind {
	limit := int64(1)
	for i := 0; i < intDigits+int(scale); i++ {
		limit *= 10
	}
	limit--
	return Kind{Name: name, Scale: scale, Min: -limit, Max: limit}
}

// The ADR-0060 R1 range table. Money is the input cap (12 integer digits);
// Report is the materialised monthly_reports figure (14: the sum of capped
// inputs, the widest that always fits int64); Dec8 is the 8-decimal columns
// (quantities, percentage rates, FX); Inflation is the two numeric(9,4)
// columns; Purity is 0 < x <= 1.
var (
	Money     = kind("money", 4, 12)
	Report    = kind("report", 4, 14)
	Dec8      = kind("dec8", 8, 10)
	Inflation = kind("inflation", 4, 5)
	Purity    = Kind{Name: "purity", Scale: 4, Min: 1, Max: 10000}
)

// Check quantises d half away from zero to the kind's scale and refuses it if
// the result is outside the range (ErrOutOfRange).
func (k Kind) Check(d decimal.Decimal) error { return k.check(d, false) }

// CheckExact is Check that refuses a digit past the scale (ErrScale) instead of
// rounding it. Restore uses it: a file's figure is never altered.
func (k Kind) CheckExact(d decimal.Decimal) error { return k.check(d, true) }

func (k Kind) check(d decimal.Decimal, exact bool) error {
	var n int64
	switch k.Scale {
	case 4:
		f, err := pick4(d, exact)
		if err != nil {
			return err
		}
		n = int64(f)
	case 8:
		f, err := pick8(d, exact)
		if err != nil {
			return err
		}
		n = int64(f)
	default:
		return fmt.Errorf("scaled: kind %s has no scale-%d type", k.Name, k.Scale)
	}
	if n < k.Min || n > k.Max {
		return fmt.Errorf("%w: %s is outside %s", ErrOutOfRange, shown(d), k.Name)
	}
	return nil
}

func pick4(d decimal.Decimal, exact bool) (Fixed4, error) {
	if exact {
		return ExactFixed4(d)
	}
	return NewFixed4(d)
}

func pick8(d decimal.Decimal, exact bool) (Fixed8, error) {
	if exact {
		return ExactFixed8(d)
	}
	return NewFixed8(d)
}
