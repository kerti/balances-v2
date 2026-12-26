package migrations_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// inventory is the PostgreSQL chain's final schema (00001-00018), extracted once
// from the catalog before the ADR-0060 swap removed that chain. The baseline is
// a hand-written re-expression of it, so this is the test that it lost nothing:
// every table, column (in order), nullability, primary key, foreign key and its
// delete rule, named CHECK, and index (columns, uniqueness, partial predicate)
// is accounted for, and the only things that differ are the ones R1-R3 say do.
type inventory struct {
	Tables map[string]struct {
		Checks  []string `json:"checks"`
		Columns []struct {
			Name     string  `json:"name"`
			Type     string  `json:"type"`
			Default  *string `json:"default"`
			Nullable bool    `json:"nullable"`
		} `json:"columns"`
		Indexes []struct {
			Name      string   `json:"name"`
			Unique    bool     `json:"unique"`
			Columns   []string `json:"columns"`
			Predicate *string  `json:"predicate"`
		} `json:"indexes"`
		PrimaryKey  []string `json:"primary_key"`
		ForeignKeys []struct {
			Columns    []string `json:"columns"`
			OnDelete   string   `json:"on_delete"`
			RefTable   string   `json:"ref_table"`
			RefColumns []string `json:"ref_columns"`
		} `json:"foreign_keys"`
	} `json:"tables"`
}

func loadInventory(t *testing.T) inventory {
	t.Helper()
	b, err := os.ReadFile("testdata/postgres_chain_inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var inv inventory
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}
	return inv
}

// sqliteType is the storage class the baseline gives each PostgreSQL type (R1,
// R3): scaled integers, text forms, 0/1 integers.
func sqliteType(pg string) string {
	switch {
	case strings.HasPrefix(pg, "numeric"), pg == "integer", pg == "boolean":
		return "INTEGER"
	case pg == "uuid", pg == "text", pg == "date", pg == "jsonb", pg == "timestamp with time zone":
		return "TEXT"
	}
	return "?" + pg
}

// sqliteDefault re-spells a PostgreSQL default, or "" when R2 removes it: the
// application supplies every instant and id, so now() and gen_random_uuid() are
// gone, and a numeric literal is stored scaled.
func sqliteDefault(pg, pgType string) (string, bool) {
	switch pg {
	case "now()", "gen_random_uuid()":
		return "", false
	case "false":
		return "0", true
	}
	pg = regexp.MustCompile(`::\w+$`).ReplaceAllString(pg, "")
	if strings.HasPrefix(pg, "'") {
		return pg, true
	}
	if strings.HasPrefix(pgType, "numeric(") {
		var p, s int
		_, _ = fmt.Sscanf(pgType, "numeric(%d,%d)", &p, &s)
		return decimal.RequireFromString(pg).Shift(int32(s)).String(), true
	}
	return pg, true
}

var normPredicate = regexp.MustCompile(`[()\s]+`)

func normalise(s string) string {
	s = regexp.MustCompile(`::\w+`).ReplaceAllString(s, "")
	return strings.TrimSpace(strings.ToLower(normPredicate.ReplaceAllString(s, " ")))
}

// covers: INV-INTEGRITY-13
func TestBaselineMatchesPostgresInventory(t *testing.T) {
	inv := loadInventory(t)
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()

	rows, err := tdb.Pool.QueryContext(ctx, `SELECT name, sql FROM sqlite_schema
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	tableSQL := map[string]string{}
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		tableSQL[name] = ddl
	}
	_ = rows.Close()

	var want, got []string
	for name := range inv.Tables {
		want = append(want, name)
	}
	for name := range tableSQL {
		got = append(got, name)
	}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, ",") != strings.Join(got, ",") {
		t.Fatalf("tables differ:\n inventory %v\n baseline  %v", want, got)
	}
	if len(want) != 29 {
		t.Errorf("%d tables, the chain had 29", len(want))
	}

	namedChecks := regexp.MustCompile(`CONSTRAINT (\w+) CHECK`)
	var columns, checks, indexes, fks int
	for _, table := range want {
		it := inv.Tables[table]
		if !strings.HasSuffix(strings.TrimSpace(tableSQL[table]), "STRICT") {
			t.Errorf("%s is not a STRICT table", table)
		}

		// Columns: order, storage class, nullability, defaults.
		type col struct {
			name, typ string
			notNull   bool
			dflt      *string
			pk        int
		}
		var cols []col
		cr, err := tdb.Pool.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?1) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		for cr.Next() {
			var c col
			var nn int
			if err := cr.Scan(&c.name, &c.typ, &nn, &c.dflt, &c.pk); err != nil {
				t.Fatal(err)
			}
			c.notNull = nn == 1
			cols = append(cols, c)
		}
		_ = cr.Close()
		if len(cols) != len(it.Columns) {
			t.Errorf("%s: %d columns, the chain had %d", table, len(cols), len(it.Columns))
			continue
		}
		for i, pc := range it.Columns {
			c := cols[i]
			columns++
			if c.name != pc.Name {
				t.Errorf("%s: column %d is %s, the chain had %s there", table, i, c.name, pc.Name)
				continue
			}
			if c.typ != sqliteType(pc.Type) {
				t.Errorf("%s.%s: %s, want %s for %s", table, c.name, c.typ, sqliteType(pc.Type), pc.Type)
			}
			if c.notNull == pc.Nullable {
				t.Errorf("%s.%s: NOT NULL = %v, the chain's nullable = %v", table, c.name, c.notNull, pc.Nullable)
			}
			wantDefault, has := "", false
			if pc.Default != nil {
				wantDefault, has = sqliteDefault(*pc.Default, pc.Type)
			}
			switch {
			case has && (c.dflt == nil || *c.dflt != wantDefault):
				t.Errorf("%s.%s: default %v, want %s", table, c.name, derefStr(c.dflt), wantDefault)
			case !has && c.dflt != nil:
				t.Errorf("%s.%s: default %s, want none (the application supplies it, R2)", table, c.name, *c.dflt)
			}
		}

		// Primary key.
		var pk []string
		byPos := map[int]string{}
		for _, c := range cols {
			if c.pk > 0 {
				byPos[c.pk] = c.name
			}
		}
		for i := 1; i <= len(byPos); i++ {
			pk = append(pk, byPos[i])
		}
		if strings.Join(pk, ",") != strings.Join(it.PrimaryKey, ",") {
			t.Errorf("%s: primary key %v, the chain had %v", table, pk, it.PrimaryKey)
		}

		// Foreign keys: pragma_foreign_key_list, one row per column.
		type fk struct{ from, ref, to, onDelete string }
		var gotFK, wantFK []string
		fr, err := tdb.Pool.QueryContext(ctx, `SELECT "from", "table", "to", on_delete FROM pragma_foreign_key_list(?1)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for fr.Next() {
			var f fk
			if err := fr.Scan(&f.from, &f.ref, &f.to, &f.onDelete); err != nil {
				t.Fatal(err)
			}
			gotFK = append(gotFK, fmt.Sprintf("%s -> %s.%s on delete %s", f.from, f.ref, f.to, f.onDelete))
		}
		_ = fr.Close()
		for _, f := range it.ForeignKeys {
			for i, c := range f.Columns {
				wantFK = append(wantFK, fmt.Sprintf("%s -> %s.%s on delete %s", c, f.RefTable, f.RefColumns[i], f.OnDelete))
			}
		}
		sort.Strings(gotFK)
		sort.Strings(wantFK)
		fks += len(wantFK)
		if strings.Join(gotFK, "\n") != strings.Join(wantFK, "\n") {
			t.Errorf("%s: foreign keys differ:\n baseline %v\n chain    %v", table, gotFK, wantFK)
		}

		// Named CHECKs keep their names.
		var gotChecks []string
		for _, m := range namedChecks.FindAllStringSubmatch(tableSQL[table], -1) {
			gotChecks = append(gotChecks, m[1])
		}
		sort.Strings(gotChecks)
		wantChecks := append([]string(nil), it.Checks...)
		sort.Strings(wantChecks)
		checks += len(wantChecks)
		if strings.Join(gotChecks, ",") != strings.Join(wantChecks, ",") {
			t.Errorf("%s: named CHECKs %v, the chain had %v", table, gotChecks, wantChecks)
		}

		// Indexes: name, uniqueness, columns, partial predicate.
		ir, err := tdb.Pool.QueryContext(ctx, `SELECT name, sql FROM sqlite_schema WHERE type = 'index' AND tbl_name = ?1 AND sql IS NOT NULL ORDER BY name`, table)
		if err != nil {
			t.Fatal(err)
		}
		gotIdx := map[string]string{}
		for ir.Next() {
			var name, ddl string
			if err := ir.Scan(&name, &ddl); err != nil {
				t.Fatal(err)
			}
			gotIdx[name] = ddl
		}
		_ = ir.Close()
		if len(gotIdx) != len(it.Indexes) {
			t.Errorf("%s: %d indexes, the chain had %d", table, len(gotIdx), len(it.Indexes))
		}
		for _, pi := range it.Indexes {
			indexes++
			ddl, ok := gotIdx[pi.Name]
			if !ok {
				t.Errorf("%s: index %s is missing", table, pi.Name)
				continue
			}
			if strings.HasPrefix(ddl, "CREATE UNIQUE") != pi.Unique {
				t.Errorf("%s: index %s unique = %v, the chain had %v", table, pi.Name, !pi.Unique, pi.Unique)
			}
			m := regexp.MustCompile(`(?is)ON \w+\s*\((.*?)\)(?:\s+WHERE\s+(.*))?$`).FindStringSubmatch(strings.TrimSpace(ddl))
			if m == nil {
				t.Errorf("%s: cannot read index %s: %s", table, pi.Name, ddl)
				continue
			}
			if normalise(m[1]) != normalise(strings.Join(pi.Columns, ", ")) {
				t.Errorf("%s: index %s on (%s), the chain had (%s)", table, pi.Name, m[1], strings.Join(pi.Columns, ", "))
			}
			wantPred := ""
			if pi.Predicate != nil {
				wantPred = normalise(*pi.Predicate)
			}
			if normalise(m[2]) != wantPred {
				t.Errorf("%s: index %s WHERE %q, the chain had %q", table, pi.Name, m[2], wantPred)
			}
		}
	}
	// The totals the ADR and the issue state; a count that drifts is a table the
	// loop above never reached.
	if columns != 352 || checks != 53 || indexes != 36 || fks != 72 {
		t.Errorf("compared %d columns, %d named CHECKs, %d indexes, %d foreign-key columns; the inventory holds 352, 53, 36, 72", columns, checks, indexes, fks)
	}
}

func derefStr(p *string) string {
	if p == nil {
		return "none"
	}
	return *p
}

// A fresh migration leaves the schema consistent: no row violates a foreign key
// (there are none), the integrity check is clean, and goose recorded the one
// baseline.
//
// covers: INV-INTEGRITY-13
func TestMigratedDatabaseIsConsistent(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()
	for _, q := range []string{"PRAGMA foreign_key_check", "PRAGMA integrity_check"} {
		rows, err := tdb.Pool.QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for rows.Next() {
			cols, _ := rows.Columns()
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, vals[0].String)
		}
		_ = rows.Close()
		if q == "PRAGMA integrity_check" && (len(out) != 1 || out[0] != "ok") {
			t.Errorf("%s = %v", q, out)
		}
		if q == "PRAGMA foreign_key_check" && len(out) != 0 {
			t.Errorf("%s reports %v", q, out)
		}
	}
	var versions int
	if err := tdb.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM goose_db_version WHERE version_id > 0`).Scan(&versions); err != nil || versions != 1 {
		t.Errorf("goose recorded %d migrations (%v), want the one baseline", versions, err)
	}
}

// Foreign keys are enforced on the connection the app and the tests use (R4),
// not merely declared: a child naming a parent that is not there is refused with
// the FK extended code, and a user's delete reaches the rows that cascade from
// it. SQLite ignores both unless `foreign_keys` is ON per connection.
//
// covers: INV-INTEGRITY-08
func TestForeignKeysAreEnforcedAndCascade(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	ctx := context.Background()
	user := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice")

	_, err := tdb.Pool.ExecContext(ctx, `INSERT INTO tags (id, household_id, name, color, created_at, updated_at)
		VALUES (?1, ?2, 'Orphan', '#000000', ?3, ?3)`,
		"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "2026-01-01T00:00:00.000Z")
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("a tag in a household that does not exist: err = %v, want a FOREIGN KEY refusal", err)
	}

	if _, err := tdb.Pool.ExecContext(ctx, `INSERT INTO local_credentials (user_id, password_hash, created_at, updated_at)
		VALUES (?1, 'x', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, user.ID); err != nil {
		t.Fatalf("seed credentials: %v", err)
	}
	count := func(table string) int {
		var n int
		if err := tdb.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("local_credentials") != 1 {
		t.Fatal("the seed did not land")
	}
	// The user is the household's founder and its rows point back at it, so cut
	// those ties first; what is under test is the cascade from users.
	for _, q := range []string{`UPDATE households SET created_by = NULL, updated_by = NULL`, `UPDATE users SET created_by = NULL, updated_by = NULL`} {
		if _, err := tdb.Pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tdb.Pool.ExecContext(ctx, `DELETE FROM users WHERE id = ?1`, user.ID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if got := count("local_credentials"); got != 0 {
		t.Errorf("%d credentials survived their user's delete: the cascade did not run", got)
	}
}
