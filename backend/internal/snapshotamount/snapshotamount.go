// Package snapshotamount derives the stored amount of a quantity × price
// snapshot (stock, mutual fund, gold). The server owns this figure on every
// write path (single create and update, bulk entry, workbook import), so a
// client-sent amount can never disagree with the quantity and price beside it.
package snapshotamount

import (
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// scale is the amount column's scale, DECIMAL(20,4) (ADR-0011).
const scale = 4

// QuantityPrice is quantity × price_per_unit, rounded half away from zero to 4
// places once, here. The exact product has up to 12 places (8 + 4); rounding it
// explicitly keeps the database from doing it silently on insert (a scaled integer would refuse the extra places), and the frontend's
// lib/decimal multiply mirrors this so the dialog previews what is stored.
func QuantityPrice(quantity, pricePerUnit decimal.Decimal) decimal.Decimal {
	return quantity.Mul(pricePerUnit).Round(scale)
}

// QuantityPriceChecked is QuantityPrice that also refuses a product outside the
// amount column's range (12 integer digits, scaled.Money): the factors are each
// within their own caps, so their product can still be wider than the column. The
// refusal is errs.ErrValueOutOfRange, a 422 on the wire, raised here instead of by
// the database (ADR-0060 R1). Every write path derives through this one.
func QuantityPriceChecked(quantity, pricePerUnit decimal.Decimal) (decimal.Decimal, error) {
	amount := QuantityPrice(quantity, pricePerUnit)
	if err := scaled.Money.Check(amount); err != nil {
		return decimal.Decimal{}, err
	}
	return amount, nil
}
