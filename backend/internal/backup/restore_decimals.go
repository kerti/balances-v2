package backup

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// sectionTables maps each Backup section that carries a decimal to the table its
// rows land in, which is how a field is found in the range table
// (scaled.Columns, ADR-0060 R1). The 42 monthly_reports figures are not here: a
// Restore rematerialises reports from inputs and never carries them.
var sectionTables = map[string]string{
	"household":               "households",
	"properties":              "property_details",
	"vehicles":                "vehicle_details",
	"liabilities":             "liabilities",
	"bonds":                   "bond_details",
	"golds":                   "gold_details",
	"time_deposits":           "time_deposit_details",
	"asset_snapshots":         "asset_snapshots",
	"liability_snapshots":     "liability_snapshots",
	"receivable_snapshots":    "receivable_snapshots",
	"investment_snapshots":    "investment_snapshots",
	"investment_transactions": "investment_transactions",
	"income":                  "income",
	"fx_rates":                "fx_rates",
	"inflation_rates":         "inflation_rates",
}

// DecimalRefusal is validateDecimals' refusal of one Backup figure: where it is
// (the section, its 1-based row, the field) and which rule it broke, never the
// figure itself. It is an ErrValidationFailed, and the Restore handlers answer it
// as 422 BACKUP_VALUE_OUT_OF_RANGE with that place as the envelope's args.
type DecimalRefusal struct {
	Section string
	Row     int
	Field   string
	// Scale is true when the figure has more decimals than its column holds, false
	// when it is outside the column's range.
	Scale bool
}

func (e *DecimalRefusal) Error() string {
	reason := "is outside the range the column holds"
	if e.Scale {
		reason = "has more decimals than the column holds"
	}
	return fmt.Sprintf("%v: %s row %d: %s %s", ErrValidationFailed, e.Section, e.Row, e.Field, reason)
}

func (e *DecimalRefusal) Unwrap() error { return ErrValidationFailed }

// A decimal field of a Backup row is one of the scaled column types (the rows are
// the sqlc models, whose decimal columns are scaled.Num4 and scaled.Num8); a bare
// decimal.Decimal is read too, for a row type that carries one.
var (
	decimalType = reflect.TypeOf(decimal.Decimal{})
	num4Type    = reflect.TypeOf(scaled.Num4{})
	num8Type    = reflect.TypeOf(scaled.Num8{})
)

// decimalOf is the figure a field holds, and whether the field is a decimal.
func decimalOf(v reflect.Value) (decimal.Decimal, bool) {
	switch v.Type() {
	case decimalType:
		return v.Interface().(decimal.Decimal), true
	case num4Type:
		return v.Interface().(scaled.Num4).Decimal, true
	case num8Type:
		return v.Interface().(scaled.Num8).Decimal, true
	}
	return decimal.Decimal{}, false
}

// validateDecimals refuses a Backup whose decimal does not fit its column: a
// value outside the column's range, or with more decimals than its scale. The
// figure is never truncated or rounded to fit (it is the user's data), and the
// error names the section, row and field. It runs with the rest of the
// envelope's validation, before any wipe, so a refused Restore changes nothing.
// A valid-today 13- to 16-digit amount in an older file is what it exists for.
//
// It walks the envelope by reflection against the range table, so a decimal
// column added later is checked as soon as it is in scaled.Columns, and a section
// or field with no entry there is itself an error rather than silently unchecked.
func validateDecimals(env *Envelope) error {
	h := reflect.ValueOf(&env.Household).Elem()
	for i := 0; i < h.NumField(); i++ {
		section := jsonName(h.Type().Field(i))
		f := h.Field(i)
		switch f.Kind() {
		case reflect.Slice:
			for r := 0; r < f.Len(); r++ {
				if err := checkRowDecimals(section, r+1, f.Index(r)); err != nil {
					return err
				}
			}
		case reflect.Struct:
			if err := checkRowDecimals(section, 1, f); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkRowDecimals(section string, rowNum int, row reflect.Value) error {
	if row.Kind() != reflect.Struct {
		return nil
	}
	for i := 0; i < row.NumField(); i++ {
		field := row.Type().Field(i)
		v := row.Field(i)
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				continue
			}
			v = v.Elem()
		}
		d, isDecimal := decimalOf(v)
		if !isDecimal {
			continue
		}
		column := jsonName(field)
		table, ok := sectionTables[section]
		if !ok {
			return fmt.Errorf("%w: %s row %d: %s is a decimal in a section with no range table", ErrValidationFailed, section, rowNum, column)
		}
		kind, ok := scaled.Lookup(table, column)
		if !ok {
			return fmt.Errorf("%w: %s row %d: %s is a decimal with no entry in the range table", ErrValidationFailed, section, rowNum, column)
		}
		if err := kind.CheckExact(d); err != nil {
			// The place, never the figure: this reaches the wire and the log, and a
			// figure is a Household's money.
			return &DecimalRefusal{Section: section, Row: rowNum, Field: column, Scale: errors.Is(err, scaled.ErrScale)}
		}
	}
	return nil
}

// jsonName is a struct field's JSON name: the tag's first part.
func jsonName(f reflect.StructField) string {
	return strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
}
