# Decimal precision for amounts, quantities, and FX rates

All numeric data is stored at uniform high precision; display formatting is currency-aware at render
time. The schema uses three precision shapes — one for monetary amounts, one for instrument
quantities, and one for FX rates — chosen for simplicity and future-proofing rather than
per-currency or per-subtype tuning.

## Decisions

| Concern | Column type | Notes |
|---|---|---|
| Monetary amount | `DECIMAL(20, 4)` | Every `(amount, currency)` value across snapshots, principal, face value, coupon amount, fee amount, income amount, etc. Headroom ~10¹⁶ in any currency. |
| Instrument quantity | `DECIMAL(20, 8)` | Stock / MutualFund / Gold quantities in snapshots and Buy/Sell transactions; future variable-quantity instruments. |
| FX rate | `DECIMAL(20, 8)` | Per-currency, per-month rates in the FX rate table (ADR-0002). |
| Rounding | half-up at display | Storage retains full precision; rounding occurs only at the display boundary. |

## Why uniform shapes

The natural alternative — per-currency precision (e.g., `INT` for IDR, `DECIMAL(20, 2)` for USD,
`DECIMAL(20, 3)` for KWD) or per-subtype quantity precision — is technically "correct" but
introduces currency- and subtype-aware code at every read/write site. For a personal-finance app
with manual data entry, the cost is real and the benefit is theoretical: no one enters fractional
rupiah, and storing 2 unused decimal places on every IDR amount costs nothing.

The 4-decimal amount shape gives FX-conversion intermediate computations room to operate without
rounding losses bleeding into stored values. The 8-decimal quantity and FX-rate shapes cover any
plausible future case (fractional shares, crypto-grade precision) without future migration.

## Display formatting (not a storage concern)

The frontend formats each stored value according to its currency's ISO 4217 convention:

- IDR → ~~no decimals~~ 2 decimals (`15.000.000,00`) — amended by [[adr-0056]]: ISO 4217 gives IDR 2 minor units
- USD → 2 decimals (`1,500.00`)
- BHD / KWD → 3 decimals
- Future crypto → up to 8 decimals

Rounding is half-up. The storage layer never rounds (one exception: a derived product, see the 2026-11-22 amendment).

## Considered alternatives

- **`DECIMAL(20, 2)` for amounts.** Rejected — breaks on currencies with >2 decimals and loses
  FX-conversion intermediate precision.
- **Per-currency precision via separate column types.** Rejected — currency-aware code burden across
  every numeric column.
- **Integer minor units (cents, rupiah-as-integers).** Rejected — common in payments engineering for
  float-rounding safety, but requires currency-aware locale code at every read/write. Decimal types
  in SQL already avoid float-rounding issues.
- **Per-subtype quantity precision** (e.g., stock `DECIMAL(20, 4)`, mutual fund `DECIMAL(20, 6)`).
  Rejected — uniform `DECIMAL(20, 8)` is generous, simple, and uniform across the Go structs that
  read these tables.
- **Banker's rounding (half-to-even) at display.** Rejected — half-up matches user intuition; no
  regulatory or systematic-bias concern at personal-finance scale.

## Consequences

- Go structs mapping these columns use a decimal type (e.g., `shopspring/decimal`) rather than
  `float64` — chosen during the tech-stack round to match the schema's exact-decimal semantics.
- Display formatting per ISO 4217 is a frontend responsibility, not a database concern.
- Aggregations sum at full precision; rounding happens once at the boundary into the UI.
- Future currencies (crypto, weird inflation indexers) are absorbed without schema migration.

## Amendment (2026-11-22): a derived product is rounded once, at derivation (#968)

A figure derived from other stored figures (a quantity × price snapshot's `amount`: up to 12 places from 8 + 4) is rounded half away from zero (half-up for positives, which is also what Postgres `NUMERIC` does) to its column's scale once, explicitly, where it is derived (`snapshotamount.QuantityPrice`, mirrored by `lib/decimal`'s `multiplyDecimals`), so the storage layer never has to round it silently.

## Amendment (2026-12-24): scaled-integer storage and a narrower input range (ADR-0060 R1, #1071)

[ADR-0060](0060-sqlite-replaces-postgres.md) R1 changes how the columns hold a decimal and narrows what a user may enter; it does not change the precision contract above.

- **Column types change.** SQLite has no exact decimal type, so every decimal column becomes an `INTEGER` holding `value × 10^scale` (10^4 for money, prices and the two inflation figures; 10^8 for quantities, position rates and FX), each with a range `CHECK`. That lands with the swap (slice 6). Until then the Postgres columns stay `numeric(20,4)` / `(20,8)`, and slice 1 makes the new contract true on Postgres first: two Go types (`internal/scaled`) convert to and from `shopspring/decimal`, and the range is checked in Go.
- **The precision contract stands.** Money and prices keep 4 decimals, quantities and rates 8; storage still does not round except at the one place a figure is derived (the 2026-11-22 amendment's quantity × price, rounded half away from zero once, explicitly, where it is derived); display is still half-up per currency. The types quantise half away from zero on the way in, which is what `NUMERIC` did. Restore never quantises: a file's figure with more decimals than its column holds is refused, not rounded.
- **The input range narrows.** The headroom the table above promised (about 10^16 for money) is no longer the cap. Money and a price per unit take **12 integer digits** (was 16), the 8-decimal columns **10** (was 12), the two inflation figures 5, purity `0 < x <= 1`. The 42 materialised `monthly_reports` figures, being sums of capped inputs, take **14** (the widest that always fits `int64`); a sum that still overflows fails that Household's reports with a 500 rather than store a wrapped or rounded figure. The backend owns the range (`scaled.Columns`); the frontend's input caps match it, and a value past it is a 422 `VALUE_OUT_OF_RANGE`, raised from Go.
