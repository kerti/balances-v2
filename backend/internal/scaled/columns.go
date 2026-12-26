package scaled

// Column names one decimal column and the kind that governs it.
type Column struct {
	Table, Column string
	Kind          Kind
}

// Columns is ADR-0060 R1's range table, encoded once: every decimal column the
// schema holds (67), each with its scale and range. It guards the edge (input
// validation, Restore, derived values) and the schema's range CHECKs say the same
// thing. Test: a column the schema has that is missing here, or a scale or range
// that disagrees with its CHECK, fails TestColumns_matchTheSQLiteSchema and
// TestColumns_schemaRangesAreTheTableRanges.
var Columns = []Column{
	{"asset_snapshots", "amount", Money},
	{"bond_details", "coupon_rate", Dec8},
	{"fx_rates", "rate", Dec8},
	{"gold_details", "purity", Purity},
	{"households", "assumed_annual_inflation", Inflation},
	{"income", "amount", Money},
	{"inflation_rates", "rate", Inflation},
	{"investment_snapshots", "amount", Money},
	{"investment_snapshots", "quantity", Dec8},
	{"investment_snapshots", "price_per_unit", Money},
	{"investment_snapshots", "accrued_interest", Money},
	{"investment_transactions", "amount", Money},
	{"investment_transactions", "quantity", Dec8},
	{"investment_transactions", "price_per_unit", Money},
	{"investment_transactions", "principal_amount", Money},
	{"investment_transactions", "interest_amount", Money},
	{"liabilities", "principal", Money},
	{"liabilities", "interest_rate", Dec8},
	{"liability_snapshots", "amount", Money},
	{"monthly_reports", "nw_total", Report},
	{"monthly_reports", "nw_assets", Report},
	{"monthly_reports", "nw_liabilities", Report},
	{"monthly_reports", "nw_receivables", Report},
	{"monthly_reports", "nw_investments", Report},
	{"monthly_reports", "earned_income_total", Report},
	{"monthly_reports", "earned_income_salary", Report},
	{"monthly_reports", "earned_income_business", Report},
	{"monthly_reports", "earned_income_rental", Report},
	{"monthly_reports", "earned_income_gift", Report},
	{"monthly_reports", "earned_income_tax_refund", Report},
	{"monthly_reports", "earned_income_insurance", Report},
	{"monthly_reports", "earned_income_other", Report},
	{"monthly_reports", "investment_return_total", Report},
	{"monthly_reports", "investment_return_stock", Report},
	{"monthly_reports", "investment_return_mutual_fund", Report},
	{"monthly_reports", "investment_return_bond", Report},
	{"monthly_reports", "investment_return_gold", Report},
	{"monthly_reports", "investment_return_time_deposit", Report},
	{"monthly_reports", "asset_value_change", Report},
	{"monthly_reports", "derived_living_expenses", Report},
	{"monthly_reports", "earned_income_pension", Report},
	{"monthly_reports", "earned_income_interest", Report},
	{"monthly_reports", "earned_income_total_routine", Report},
	{"monthly_reports", "earned_income_rental_routine", Report},
	{"monthly_reports", "earned_income_pension_routine", Report},
	{"monthly_reports", "earned_income_interest_routine", Report},
	{"monthly_reports", "passive_coupon_cash", Report},
	{"monthly_reports", "investment_return_low", Report},
	{"monthly_reports", "investment_return_medium", Report},
	{"monthly_reports", "investment_return_high", Report},
	{"monthly_reports", "investment_value_stock", Report},
	{"monthly_reports", "investment_value_mutual_fund", Report},
	{"monthly_reports", "investment_value_bond", Report},
	{"monthly_reports", "investment_value_gold", Report},
	{"monthly_reports", "investment_value_time_deposit", Report},
	{"monthly_reports", "investment_value_low", Report},
	{"monthly_reports", "investment_value_medium", Report},
	{"monthly_reports", "investment_value_high", Report},
	{"monthly_reports", "investment_placement", Report},
	{"monthly_reports", "write_offs", Report},
	{"monthly_reports", "tracking_changes", Report},
	{"property_details", "acquisition_cost", Money},
	{"property_details", "annual_appreciation_rate", Dec8},
	{"receivable_snapshots", "amount", Money},
	{"time_deposit_details", "principal", Money},
	{"time_deposit_details", "interest_rate", Dec8},
	{"vehicle_details", "annual_depreciation_rate", Dec8},
}

var byName = func() map[string]Kind {
	m := make(map[string]Kind, len(Columns))
	for _, c := range Columns {
		m[c.Table+"."+c.Column] = c.Kind
	}
	return m
}()

// Lookup returns the kind of table.column.
func Lookup(table, column string) (Kind, bool) {
	k, ok := byName[table+"."+column]
	return k, ok
}
