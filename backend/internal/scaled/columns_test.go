package scaled_test

import (
	"context"
	"strings"
	"testing"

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

// The table is the schema's: every numeric column Postgres has is in it, at the
// scale it declares, and nothing in it is missing from the schema. A migration
// that adds a decimal column fails here until the range table names it, so no
// column reaches slice 6 without a range.
//
// covers: INV-CONTRACT-08
func TestColumns_matchThePostgresSchema(t *testing.T) {
	pool := testutil.NewTestDB(t).Pool
	rows, err := pool.QueryContext(context.Background(), `
		SELECT table_name, column_name, numeric_scale
		FROM information_schema.columns
		WHERE table_schema = 'public' AND data_type = 'numeric'`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()

	inSchema := map[string]int32{}
	for rows.Next() {
		var table, column string
		var scale int32
		if err := rows.Scan(&table, &column, &scale); err != nil {
			t.Fatalf("scan: %v", err)
		}
		inSchema[table+"."+column] = scale
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}

	inTable := map[string]bool{}
	for _, c := range scaled.Columns {
		key := c.Table + "." + c.Column
		inTable[key] = true
		scale, ok := inSchema[key]
		if !ok {
			t.Errorf("%s is in the range table but is not a numeric column", key)
			continue
		}
		if scale != c.Kind.Scale {
			t.Errorf("%s: schema scale %d, kind %s says %d", key, scale, c.Kind.Name, c.Kind.Scale)
		}
	}
	var missing []string
	for key := range inSchema {
		if !inTable[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		t.Errorf("numeric columns with no range in scaled.Columns: %s", strings.Join(missing, ", "))
	}
}
