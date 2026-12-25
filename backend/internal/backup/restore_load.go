package backup

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Restore's load path (ADR-0036, amended by ADR-0060 R7). The decoded envelope's
// rows go in as typed INSERTs, one prepared statement per section, in the
// envelope's own section order, inside Commit's single transaction. Nothing here
// is Postgres-specific: plain INSERT and UPDATE with positional parameters, no
// json_populate_recordset, no reliance on the engine checking foreign keys at
// statement end, no deferral.
//
// A row's values are the file's own: ids and every created_at/updated_at/
// deleted_at go in exactly as the file carries them (the database's clock and id
// generator are never asked, ADR-0060 R2), and the typed values (dbtime.Instant,
// decimal.Decimal, uuid.UUID) write themselves in one canonical form.
//
// Two passes make the foreign keys that point at the same table, or round a
// cycle, load without any deferral:
//
//	pass 1 inserts every row with its twoPassColumns left NULL;
//	pass 2 sets exactly those columns, by id, once every row exists.
//
// Pass 2 touches nothing else, so updated_at, the report watermark's only
// trigger (ADR-0006), does not move.

// twoPassColumn is a foreign-key column Restore loads in pass 2.
type twoPassColumn struct {
	Table  string
	Column string
}

// twoPassColumns is the whole list: the one Go value the load path, the pass-2
// statements and the schema tests (TestSchemaForeignKeys_..., and slice 6's
// SQLite spelling of the same enumeration) all read.
//
//   - users.created_by / updated_by point at users: a self-reference.
//   - households.created_by / updated_by point at users, and users.household_id
//     points back (NOT NULL, so it cannot be the deferred edge): the cycle.
//   - investments.rolled_from_investment_id points at investments.
//   - the four snapshot tables' supersedes point at their own table.
//
// Every column here is nullable. A new self-referential or cyclic foreign key
// fails TestSchemaForeignKeys_EverySelfReferenceAndCycleIsTwoPass until it is
// added; a column that is added without being removed from its section's
// columns fails TestLoadSections_EveryFieldReachesAStatement.
var twoPassColumns = []twoPassColumn{
	{"households", "created_by"},
	{"households", "updated_by"},
	{"users", "created_by"},
	{"users", "updated_by"},
	{"investments", "rolled_from_investment_id"},
	{"asset_snapshots", "supersedes"},
	{"liability_snapshots", "supersedes"},
	{"receivable_snapshots", "supersedes"},
	{"investment_snapshots", "supersedes"},
}

// twoPassFor is table's pass-2 columns, in twoPassColumns order.
func twoPassFor(table string) []string {
	var cols []string
	for _, c := range twoPassColumns {
		if c.Table == table {
			cols = append(cols, c.Column)
		}
	}
	return cols
}

// loadSection is one Backup section and the INSERT that loads it.
type loadSection struct {
	// section is the HouseholdData field's JSON name, which is how the rows are
	// found in the envelope.
	section string
	// table is where the rows land.
	table string
	// columns are the INSERT's columns, in placeholder order: every column of the
	// row struct (its JSON name is the column's name) except that table's
	// twoPassColumns.
	columns []string
}

// loadSections is every section, in the envelope's own order, which is
// parents-before-children (INV-BACKUP-04). TestLoadSections_* pin the order to
// HouseholdData's field order and each foreign key's parent ahead of its child.
var loadSections = []loadSection{
	{"household", "households", []string{"id", "display_name", "reporting_currency", "created_at", "updated_at", "deleted_at", "multi_currency_enabled", "assumed_annual_inflation"}},
	{"users", "users", []string{"id", "household_id", "display_name", "email", "google_sub", "locale", "time_zone", "created_at", "updated_at", "deleted_at", "nickname", "picture_url", "theme"}},
	{"tags", "tags", []string{"id", "household_id", "name", "color", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"assets", "assets", []string{"id", "household_id", "display_name", "description", "subtype", "ownership_type", "sole_owner_user_id", "native_currency", "status", "terminated_at", "termination_note", "created_by", "created_at", "updated_by", "updated_at", "deleted_at", "tag_id", "entry_type"}},
	{"bank_accounts", "bank_account_details", []string{"asset_id", "bank_name", "account_number", "account_type"}},
	{"properties", "property_details", []string{"asset_id", "property_type", "address", "acquisition_date", "acquisition_cost", "annual_appreciation_rate"}},
	{"vehicles", "vehicle_details", []string{"asset_id", "vehicle_type", "make", "model", "year", "plate_number", "annual_depreciation_rate"}},
	{"liabilities", "liabilities", []string{"id", "household_id", "display_name", "description", "subtype", "ownership_type", "sole_owner_user_id", "native_currency", "status", "terminated_at", "termination_note", "counterparty_name", "principal", "interest_rate", "term_months", "start_date", "maturity_date", "created_by", "created_at", "updated_by", "updated_at", "deleted_at", "tag_id", "entry_type"}},
	{"receivables", "receivables", []string{"id", "household_id", "display_name", "description", "ownership_type", "sole_owner_user_id", "native_currency", "status", "terminated_at", "termination_note", "counterparty_name", "due_date", "created_by", "created_at", "updated_by", "updated_at", "deleted_at", "tag_id", "entry_type"}},
	{"investments", "investments", []string{"id", "household_id", "display_name", "description", "subtype", "ownership_type", "sole_owner_user_id", "native_currency", "status", "terminated_at", "termination_note", "created_by", "created_at", "updated_by", "updated_at", "deleted_at", "risk_profile", "tag_id", "entry_type"}},
	{"stocks", "stock_details", []string{"investment_id", "ticker", "exchange"}},
	{"mutual_funds", "mutual_fund_details", []string{"investment_id", "fund_code", "fund_manager", "fund_type"}},
	{"bonds", "bond_details", []string{"investment_id", "bond_type", "issuer", "coupon_rate", "coupon_frequency", "maturity_date", "series_code", "coupon_disposition"}},
	{"golds", "gold_details", []string{"investment_id", "form", "purity"}},
	{"time_deposits", "time_deposit_details", []string{"investment_id", "bank_name", "principal", "interest_rate", "term_months", "placement_date", "maturity_date", "rollover_policy"}},
	{"asset_snapshots", "asset_snapshots", []string{"id", "asset_id", "year_month", "amount", "currency", "as_of_date", "description", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"liability_snapshots", "liability_snapshots", []string{"id", "liability_id", "year_month", "amount", "currency", "as_of_date", "description", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"receivable_snapshots", "receivable_snapshots", []string{"id", "receivable_id", "year_month", "amount", "currency", "as_of_date", "description", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"investment_snapshots", "investment_snapshots", []string{"id", "investment_id", "year_month", "amount", "currency", "quantity", "price_per_unit", "accrued_interest", "as_of_date", "description", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"investment_transactions", "investment_transactions", []string{"id", "investment_id", "transaction_type", "transaction_date", "currency", "description", "amount", "quantity", "price_per_unit", "principal_amount", "interest_amount", "principal_disposition", "interest_disposition", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"income", "income", []string{"id", "household_id", "date", "amount", "currency", "category", "description", "ownership_type", "sole_owner_user_id", "created_by", "created_at", "updated_by", "updated_at", "deleted_at", "regularity"}},
	{"fx_rates", "fx_rates", []string{"id", "household_id", "year_month", "currency", "rate", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
	{"inflation_rates", "inflation_rates", []string{"id", "household_id", "year_month", "rate", "created_by", "created_at", "updated_by", "updated_at", "deleted_at"}},
}

// insertStatement is the section's pass-1 INSERT: one placeholder per column.
// table and columns are fixed internal identifiers, never user input.
func (s loadSection) insertStatement() string {
	ph := make([]string, len(s.columns))
	for i := range ph {
		ph[i] = "$" + strconv.Itoa(i+1)
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", s.table, strings.Join(s.columns, ", "), strings.Join(ph, ", "))
}

// passTwoStatement is the table's pass-2 UPDATE: $1 is the row's id, $2.. the
// twoPassColumns, in order. It sets those columns and no other. A table with no
// twoPassColumns has none.
func passTwoStatement(table string) string {
	cols := twoPassFor(table)
	if len(cols) == 0 {
		return ""
	}
	set := make([]string, len(cols))
	for i, c := range cols {
		set[i] = c + " = $" + strconv.Itoa(i+2)
	}
	// id alone is safe without a household filter: pass 1 has just inserted this
	// id in the same transaction, and an id held by another household would have
	// failed pass 1 on the primary key.
	return fmt.Sprintf("UPDATE %s SET %s WHERE id = $1", table, strings.Join(set, ", "))
}

// columnFields maps a row struct's column names (its JSON names) to field
// indexes: how a value is found for a column.
func columnFields(t reflect.Type) map[string]int {
	m := make(map[string]int, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name := jsonName(t.Field(i)); name != "" && name != "-" {
			m[name] = i
		}
	}
	return m
}

// rowValues is the row's value for each column, in order.
func rowValues(row reflect.Value, fields map[string]int, columns []string) ([]any, error) {
	args := make([]any, len(columns))
	for i, c := range columns {
		idx, ok := fields[c]
		if !ok {
			return nil, fmt.Errorf("%s has no field for column %q", row.Type(), c)
		}
		args[i] = row.Field(idx).Interface()
	}
	return args, nil
}

// sectionRowType is the Go type of a section's rows.
func sectionRowType(section string) reflect.Type {
	h := reflect.TypeOf(HouseholdData{})
	for i := 0; i < h.NumField(); i++ {
		if jsonName(h.Field(i)) == section {
			t := h.Field(i).Type
			if t.Kind() == reflect.Slice {
				return t.Elem()
			}
			return t
		}
	}
	return nil
}

// sectionRows is the envelope's rows for a section: the slice's elements, or the
// one struct a non-slice section (the Household) holds.
func sectionRows(d *HouseholdData, section string) ([]reflect.Value, error) {
	h := reflect.ValueOf(d).Elem()
	for i := 0; i < h.NumField(); i++ {
		if jsonName(h.Type().Field(i)) != section {
			continue
		}
		f := h.Field(i)
		if f.Kind() == reflect.Slice {
			rows := make([]reflect.Value, f.Len())
			for r := range rows {
				rows[r] = f.Index(r)
			}
			return rows, nil
		}
		return []reflect.Value{f}, nil
	}
	return nil, fmt.Errorf("the envelope has no section %q", section)
}

// loadHousehold inserts the backup's Household verbatim, parents-before-children
// (ADR-0036), in two passes (see the file's comment): every row with its
// twoPassColumns NULL, then those columns alone.
func loadHousehold(ctx context.Context, tx *sql.Tx, d *HouseholdData) error {
	for _, s := range loadSections {
		if err := insertSection(ctx, tx, d, s); err != nil {
			return err
		}
	}
	for _, s := range loadSections {
		if err := backfillSection(ctx, tx, d, s); err != nil {
			return err
		}
	}
	return nil
}

// insertSection is pass 1 for one section.
func insertSection(ctx context.Context, tx *sql.Tx, d *HouseholdData, s loadSection) error {
	rows, err := sectionRows(d, s.section)
	if err != nil {
		return fmt.Errorf("restore load %s: %w", s.table, err)
	}
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, s.insertStatement())
	if err != nil {
		return fmt.Errorf("restore load %s: prepare: %w", s.table, err)
	}
	defer func() { _ = stmt.Close() }()

	fields := columnFields(rows[0].Type())
	for _, row := range rows {
		args, err := rowValues(row, fields, s.columns)
		if err != nil {
			return fmt.Errorf("restore load %s: %w", s.table, err)
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("restore load %s: %w", s.table, err)
		}
	}
	return nil
}

// backfillSection is pass 2 for one section: it sets the section's
// twoPassColumns on the rows that carry a value for any of them, and nothing
// else on any row.
func backfillSection(ctx context.Context, tx *sql.Tx, d *HouseholdData, s loadSection) error {
	cols := twoPassFor(s.table)
	if len(cols) == 0 {
		return nil
	}
	rows, err := sectionRows(d, s.section)
	if err != nil {
		return fmt.Errorf("restore link %s: %w", s.table, err)
	}
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, passTwoStatement(s.table))
	if err != nil {
		return fmt.Errorf("restore link %s: prepare: %w", s.table, err)
	}
	defer func() { _ = stmt.Close() }()

	fields := columnFields(rows[0].Type())
	for _, row := range rows {
		args, err := rowValues(row, fields, append([]string{"id"}, cols...))
		if err != nil {
			return fmt.Errorf("restore link %s: %w", s.table, err)
		}
		linked := false
		for _, v := range args[1:] {
			if p := reflect.ValueOf(v); p.Kind() == reflect.Pointer && !p.IsNil() {
				linked = true
			}
		}
		if !linked {
			continue
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("restore link %s: %w", s.table, err)
		}
	}
	return nil
}
