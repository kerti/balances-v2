package scaled_test

import (
	"context"
	"database/sql"
	"math"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/dberr"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// The table is ADR-0060 R1's: 67 columns, 42 of them monthly_reports figures,
// and per kind the counts the ADR names.
//
// covers: INV-CONTRACT-08
func TestColumns_countsMatchTheADR(t *testing.T) {
	byKind := map[string]int{}
	reports := 0
	for _, c := range scaled.Columns {
		byKind[c.Kind.Name]++
		if c.Table == "monthly_reports" {
			reports++
			if c.Kind != scaled.Report {
				t.Errorf("monthly_reports.%s must be the report kind, got %s", c.Column, c.Kind.Name)
			}
		}
	}
	if len(scaled.Columns) != 67 {
		t.Errorf("columns: want 67, got %d", len(scaled.Columns))
	}
	if reports != 42 {
		t.Errorf("monthly_reports figures: want 42, got %d", reports)
	}
	// 56 numeric(20,4) money columns: 42 report figures + 14 inputs.
	want := map[string]int{"money": 14, "report": 42, "dec8": 8, "inflation": 2, "purity": 1}
	for k, n := range want {
		if byKind[k] != n {
			t.Errorf("kind %s: want %d columns, got %d", k, n, byKind[k])
		}
	}
}

// Lookup finds a column by table and name, and refuses an unknown one.
//
// covers: INV-CONTRACT-08
func TestColumns_lookup(t *testing.T) {
	k, ok := scaled.Lookup("asset_snapshots", "amount")
	if !ok || k != scaled.Money {
		t.Errorf("asset_snapshots.amount: want money, got %v %v", k.Name, ok)
	}
	if k, ok := scaled.Lookup("gold_details", "purity"); !ok || k != scaled.Purity {
		t.Errorf("gold_details.purity: want purity, got %v %v", k.Name, ok)
	}
	if _, ok := scaled.Lookup("asset_snapshots", "nope"); ok {
		t.Error("an unknown column must not resolve")
	}
}

// schemaColumns reads every column of every application table through
// pragma_table_info: "table.column" -> declared type.
func schemaColumns(t *testing.T, pool *sql.DB) map[string]string {
	t.Helper()
	rows, err := pool.QueryContext(context.Background(), `
		SELECT m.name, p.name, p.type
		FROM sqlite_schema m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\' AND m.name <> 'goose_db_version'`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var table, column, typ string
		if err := rows.Scan(&table, &column, &typ); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out[table+"."+column] = typ
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// columnDefinition is the text of one column's definition inside its table's
// CREATE statement: the type, NOT NULL and the column-level CHECK, as the
// baseline spells them (one column per line).
func columnDefinition(t *testing.T, pool *sql.DB, table, column string) string {
	t.Helper()
	var ddl string
	if err := pool.QueryRowContext(context.Background(),
		`SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = ?1`, table).Scan(&ddl); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	for _, line := range strings.Split(ddl, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, column+" ") {
			return strings.TrimSuffix(line, ",")
		}
	}
	t.Fatalf("%s.%s: no column definition found in %q", table, column, ddl)
	return ""
}

// The table is the schema's: every decimal column the schema holds is in it,
// stored as an INTEGER, and nothing in it is missing from the schema. A decimal
// column is an INTEGER column that carries a range CHECK (BETWEEN); the few
// INTEGER columns that are not decimals are named below. A migration that adds a
// decimal column fails here until the range table names it, so no column reaches
// the database without a range.
//
// covers: INV-CONTRACT-08
func TestColumns_matchTheSQLiteSchema(t *testing.T) {
	pool := testutil.NewTestDB(t).Pool
	inSchema := schemaColumns(t, pool)

	// INTEGER columns that hold a count or a flag, not a scaled decimal. The Go
	// type (int32) owns the bound of a plain count.
	notDecimals := map[string]bool{
		"vehicle_details.year":             true,
		"liabilities.term_months":          true,
		"time_deposit_details.term_months": true,
		"monthly_reports.engine_version":   true,
	}

	inTable := map[string]bool{}
	for _, c := range scaled.Columns {
		key := c.Table + "." + c.Column
		inTable[key] = true
		typ, ok := inSchema[key]
		if !ok {
			t.Errorf("%s is in the range table but is not a column", key)
			continue
		}
		if typ != "INTEGER" {
			t.Errorf("%s: schema type %s, a scaled decimal is an INTEGER", key, typ)
		}
		if def := columnDefinition(t, pool, c.Table, c.Column); !strings.Contains(def, "BETWEEN") {
			t.Errorf("%s has no range CHECK: %s", key, def)
		}
	}

	var missing []string
	for key, typ := range inSchema {
		if typ != "INTEGER" || inTable[key] || notDecimals[key] {
			continue
		}
		table, column, _ := strings.Cut(key, ".")
		def := columnDefinition(t, pool, table, column)
		if strings.Contains(def, "PRIMARY KEY") || strings.Contains(def, "IN (0, 1)") {
			continue // a rowid-style key or a flag
		}
		missing = append(missing, key)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("INTEGER columns with no range in scaled.Columns (add them, or name them as not decimals): %s", strings.Join(missing, ", "))
	}
}

// The schema holds exactly the range the table says, at both edges and both
// signs: each column's own definition (type, NOT NULL and its CHECK, lifted from
// sqlite_schema) is built into a probe STRICT table, and the boundary is
// accepted while one past it is refused. income.amount is the one column with a
// second, named rule (it must be positive), which the probe carries too.
//
// covers: INV-CONTRACT-08
func TestColumns_schemaRangesAreTheTableRanges(t *testing.T) {
	pool := testutil.NewTestDB(t).Pool
	ctx := context.Background()

	positiveOnly := map[string]string{"income.amount": "income_amount_check"}

	for _, c := range scaled.Columns {
		key := c.Table + "." + c.Column
		t.Run(key, func(t *testing.T) {
			def := columnDefinition(t, pool, c.Table, c.Column)
			// The first token is the column name; the probe's column is always "v".
			def = "v " + strings.TrimPrefix(def, c.Column+" ")
			def = regexp.MustCompile(`\b`+c.Column+`\b`).ReplaceAllString(def, "v")
			if named, ok := positiveOnly[key]; ok {
				def += ", CONSTRAINT " + named + " CHECK (v > 0)"
			}
			probe := "probe_" + strings.ReplaceAll(key, ".", "_")
			if _, err := pool.ExecContext(ctx, "CREATE TABLE "+probe+" (id INTEGER PRIMARY KEY, "+def+") STRICT"); err != nil {
				t.Fatalf("probe table: %v\n%s", err, def)
			}

			lo, hi := c.Kind.Min, c.Kind.Max
			if _, positive := positiveOnly[key]; positive {
				lo = 1
			}
			accepted := []int64{lo, hi, 0, 1, -1}
			refused := []int64{hi + 1, lo - 1}
			if hi == math.MaxInt64 || lo == math.MinInt64 {
				t.Fatalf("%s: a bound at the int64 edge cannot be probed one past", key)
			}
			if positive := lo == 1; positive {
				accepted = []int64{lo, hi, 1}
				refused = append(refused, 0, -1)
			}
			for _, v := range accepted {
				if _, err := pool.ExecContext(ctx, "INSERT INTO "+probe+" (v) VALUES (?1)", v); err != nil {
					t.Errorf("%d refused, want accepted (range %d..%d): %v", v, c.Kind.Min, c.Kind.Max, err)
				}
			}
			for _, v := range refused {
				if _, err := pool.ExecContext(ctx, "INSERT INTO "+probe+" (v) VALUES (?1)", v); err == nil {
					t.Errorf("%d accepted, want refused (range %d..%d)", v, c.Kind.Min, c.Kind.Max)
				} else if dberr.Classify(err) != dberr.KindCheck {
					t.Errorf("%d refused with %v, want a CHECK violation", v, err)
				}
			}
			// STRICT refuses a fraction and text that is not an integer, so neither is
			// ever stored in place of a scaled value. (It converts a lossless '12' or
			// 2.0 to 12 and 2: the Go types own refusing non-integral input, R1.)
			for _, bad := range []any{1.5, "abc"} {
				if _, err := pool.ExecContext(ctx, "INSERT INTO "+probe+" (v) VALUES (?1)", bad); err == nil {
					t.Errorf("%#v accepted into an INTEGER column", bad)
				}
			}
		})
	}
}
