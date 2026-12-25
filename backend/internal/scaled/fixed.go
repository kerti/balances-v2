// Package scaled holds the decimal storage contract of ADR-0060 R1: every one of
// Balances' 67 decimal columns is a whole number of 10^-scale units (a scale-4
// and a scale-8 type), with a range per column.
//
// The types are the conversion and nothing else. All arithmetic stays in
// shopspring/decimal; a stored integer is only ever produced here (quantised
// half away from zero, as NUMERIC did) or read back into a decimal. The one
// int64 arithmetic is the conversion's multiply by 10 per place of scale,
// written overflow-checked. The package is a leaf (it imports nothing of the
// application) so the HTTP layer, the repo and Restore can all hold it.
//
// On Postgres these types guard the edge (input validation, Restore, derived
// values) while the columns are still NUMERIC; the SQLite swap stores them.
package scaled

import (
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/errs"
)

var (
	// ErrOutOfRange is a value that does not fit: past int64 once scaled, or past
	// its column's range. It is errs.ErrValueOutOfRange, so the HTTP layer's
	// sentinel mapping answers it 422 without this package knowing about HTTP.
	ErrOutOfRange = errs.ErrValueOutOfRange
	// ErrScale is a value with more decimals than its column holds, refused by the
	// exact constructors (Restore) rather than rounded.
	ErrScale = errors.New("scaled: more decimals than the column holds")
)

// Fixed4 is a decimal stored as value x 10^4 (money, prices, the 4-decimal rates).
type Fixed4 int64

// Fixed8 is a decimal stored as value x 10^8 (quantities, the percentage rates, FX).
type Fixed8 int64

// NewFixed4 quantises d half away from zero to 4 decimals. It refuses only a
// value that does not fit int64 (ErrOutOfRange); a column's own range is
// Kind.Check's job.
func NewFixed4(d decimal.Decimal) (Fixed4, error) {
	n, err := toStored(d, 4, false)
	return Fixed4(n), err
}

// ExactFixed4 is NewFixed4 that refuses a digit past the 4th decimal (ErrScale)
// instead of rounding it. A trailing zero is not a digit.
func ExactFixed4(d decimal.Decimal) (Fixed4, error) {
	n, err := toStored(d, 4, true)
	return Fixed4(n), err
}

// Decimal returns the exact value.
func (f Fixed4) Decimal() decimal.Decimal { return decimal.New(int64(f), -4) }

// NewFixed8 quantises d half away from zero to 8 decimals.
func NewFixed8(d decimal.Decimal) (Fixed8, error) {
	n, err := toStored(d, 8, false)
	return Fixed8(n), err
}

// ExactFixed8 is NewFixed8 that refuses a digit past the 8th decimal.
func ExactFixed8(d decimal.Decimal) (Fixed8, error) {
	n, err := toStored(d, 8, true)
	return Fixed8(n), err
}

// Decimal returns the exact value.
func (f Fixed8) Decimal() decimal.Decimal { return decimal.New(int64(f), -8) }

// toStored is round-half-away(d x 10^scale) as an int64, or exact: the same
// without rounding, refusing a remainder. The exponent decides the path before
// any big arithmetic, so "1E+2000000000" and "1E-2000000000" cost nothing.
func toStored(d decimal.Decimal, scale int32, exact bool) (int64, error) {
	coef := d.Coefficient()
	if coef.Sign() == 0 {
		return 0, nil
	}
	shift := int64(d.Exponent()) + int64(scale)

	if shift >= 0 {
		// No digit is dropped: coefficient x 10^shift, every step overflow-checked.
		if !coef.IsInt64() || shift > 18 {
			return 0, outOfRange(d)
		}
		n := coef.Int64()
		for i := int64(0); i < shift; i++ {
			var ok bool
			if n, ok = mulTen(n); !ok {
				return 0, outOfRange(d)
			}
		}
		return n, nil
	}

	// -shift digits are dropped. More of them than the coefficient has leaves
	// less than half a unit, which rounds to zero without building 10^-shift.
	drop := -shift
	if drop > int64(len(new(big.Int).Abs(coef).String())) {
		if exact {
			return 0, scaleErr(d, scale)
		}
		return 0, nil
	}
	pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(drop), nil)
	q, r := new(big.Int).QuoRem(coef, pow, new(big.Int))
	if exact {
		if r.Sign() != 0 {
			return 0, scaleErr(d, scale)
		}
	} else if new(big.Int).Abs(r).Lsh(new(big.Int).Abs(r), 1).Cmp(pow) >= 0 {
		// |remainder| x 2 >= 10^drop: the dropped part is at least half a unit.
		q.Add(q, big.NewInt(int64(coef.Sign())))
	}
	if !q.IsInt64() {
		return 0, outOfRange(d)
	}
	return q.Int64(), nil
}

// mulTen is n x 10, reporting overflow instead of wrapping.
func mulTen(n int64) (int64, bool) {
	if n > math.MaxInt64/10 || n < math.MinInt64/10 {
		return 0, false
	}
	return n * 10, true
}

// shown renders d for an error message without expanding the exponent: String()
// of 1E-2000000000 is a two-gigabyte string.
func shown(d decimal.Decimal) string {
	if e := d.Exponent(); e > 40 || e < -40 {
		return fmt.Sprintf("%sE%+d", d.Coefficient().String(), e)
	}
	return d.String()
}

func outOfRange(d decimal.Decimal) error {
	return fmt.Errorf("%w: %s", ErrOutOfRange, shown(d))
}

func scaleErr(d decimal.Decimal, scale int32) error {
	return fmt.Errorf("%w: %s has more than %d", ErrScale, shown(d), scale)
}
