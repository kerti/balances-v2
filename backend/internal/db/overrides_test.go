package db_test

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"testing"
)

// sqlc.yaml types every column whose Go type is not its SQLite storage class
// (ADR-0060 R3): a STRICT table only has INTEGER and TEXT, so a uuid, an
// instant, a date, a scaled decimal, a boolean and a JSON document all come out
// as a bare string or int64 unless an override says otherwise. This holds the
// override list to the baseline column by column, using the PostgreSQL chain's
// inventory for what each column is: a column added without its override would
// compile into a bare string and a wrong wire type, silently.
//
// covers: INV-INTEGRITY-09
func TestSqlcOverridesCoverEveryTypedColumn(t *testing.T) {
	yaml, err := os.ReadFile("../../sqlc.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type override struct {
		typ     string
		pointer bool
	}
	got := map[string]override{}
	block := regexp.MustCompile(`(?m)^\s+- column: "([a-z_]+\.[a-z_0-9]+)"\n\s+go_type:\n((?:\s{14,}.*\n)+)`)
	for _, m := range block.FindAllStringSubmatch(string(yaml), -1) {
		o := override{}
		if tm := regexp.MustCompile(`type: "(\w+)"`).FindStringSubmatch(m[2]); tm != nil {
			o.typ = tm[1]
		}
		o.pointer = regexp.MustCompile(`pointer: true`).MatchString(m[2])
		if _, dup := got[m[1]]; dup {
			t.Errorf("%s is overridden twice", m[1])
		}
		got[m[1]] = o
	}
	if len(got) < 200 {
		t.Fatalf("read %d overrides: the parse is broken", len(got))
	}

	b, err := os.ReadFile("../migrations/testdata/postgres_chain_inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var inv struct {
		Tables map[string]struct {
			Columns []struct {
				Name     string `json:"name"`
				Type     string `json:"type"`
				Nullable bool   `json:"nullable"`
			} `json:"columns"`
		} `json:"tables"`
	}
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}

	wantType := map[string]string{
		"uuid":                     "UUID",
		"timestamp with time zone": "Instant",
		"date":                     "Date",
		"numeric(20,4)":            "Num4",
		"numeric(9,4)":             "Num4",
		"numeric(5,4)":             "Num4",
		"numeric(20,8)":            "Num8",
		"jsonb":                    "Text",
		"boolean":                  "bool",
		"integer":                  "int32",
	}
	wanted := map[string]bool{}
	var problems []string
	for table, tt := range inv.Tables {
		for _, c := range tt.Columns {
			want, typed := wantType[c.Type]
			if !typed {
				continue // text: a string is its Go type
			}
			key := table + "." + c.Name
			wanted[key] = true
			o, ok := got[key]
			switch {
			case !ok:
				problems = append(problems, key+" ("+c.Type+") has no override: it would be a bare string or int64")
			case o.typ != want:
				problems = append(problems, key+" is overridden to "+o.typ+", want "+want+" for "+c.Type)
			case want == "Instant" && o.pointer:
				// A nullable instant carries its own Valid flag (dbtime.Instant): never a pointer.
				problems = append(problems, key+" is a pointer to an Instant, which already carries NULL")
			case want != "Instant" && o.pointer != c.Nullable && c.Type != "jsonb" && c.Type != "integer":
				problems = append(problems, key+": pointer does not follow nullability")
			}
		}
	}
	for key := range got {
		if !wanted[key] {
			problems = append(problems, key+" is overridden but no such typed column exists")
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
	if len(wanted) != len(got) {
		t.Errorf("%d typed columns, %d overrides", len(wanted), len(got))
	}
}
