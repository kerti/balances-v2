package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// ---------------------------------------------------------------------------
// The foreign-key enumeration (ADR-0060 R7).
//
// checkTwoPassCoverage is engine-neutral: it takes the schema's foreign keys as
// plain edges, so the Postgres spelling here (pg_constraint) and slice 6's
// SQLite one (pragma_foreign_key_list) feed the same check, against the same
// twoPassColumns.
// ---------------------------------------------------------------------------

// fkEdge is one single-column foreign key: Table.Column references Parent.
type fkEdge struct {
	Table     string
	Column    string
	Parent    string
	NotNull   bool
	Composite bool
}

// reaches reports whether to is reachable from from along parents (a DFS over
// child to parent edges).
func reaches(parents map[string][]string, from, to string) bool {
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(n string) bool {
		if n == to {
			return true
		}
		if seen[n] {
			return false
		}
		seen[n] = true
		for _, p := range parents[n] {
			if walk(p) {
				return true
			}
		}
		return false
	}
	return walk(from)
}

// checkTwoPassCoverage returns what is wrong with twoPass as the answer to the
// schema's foreign keys, given the tables Restore loads in the order it loads
// them. It detects cycles; it does not count anything.
//
//  1. Every foreign key left once the two-pass columns are removed must be
//     acyclic: no self-reference, no path back to its own table. An edge that
//     fails this is a self-referential or cyclic foreign key that is not on the
//     list.
//  2. Every two-pass column is a real, nullable, single-column foreign key that
//     is itself self-referential or on a cycle (a stale or needless entry is as
//     wrong as a missing one: pass 1 must be able to leave it NULL, and nothing
//     else may be deferred).
//  3. With those columns out of the way, every foreign key's parent table is
//     loaded before its child (a parent Restore does not load at all is wrong).
func checkTwoPassCoverage(edges []fkEdge, twoPass []twoPassColumn, loadOrder []string) []string {
	var problems []string
	listed := map[twoPassColumn]bool{}
	for _, c := range twoPass {
		listed[c] = true
	}

	all := map[string][]string{}
	rest := map[string][]string{}
	var remaining []fkEdge
	byColumn := map[twoPassColumn]fkEdge{}
	for _, e := range edges {
		if e.Composite {
			problems = append(problems, fmt.Sprintf("%s.%s is part of a composite foreign key: the two-pass model is single-column", e.Table, e.Column))
		}
		all[e.Table] = append(all[e.Table], e.Parent)
		col := twoPassColumn{e.Table, e.Column}
		byColumn[col] = e
		if listed[col] {
			continue
		}
		rest[e.Table] = append(rest[e.Table], e.Parent)
		remaining = append(remaining, e)
	}

	for _, c := range twoPass {
		e, ok := byColumn[c]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("two-pass column %s.%s is not a foreign key in the schema (stale entry)", c.Table, c.Column))
		case e.NotNull:
			problems = append(problems, fmt.Sprintf("two-pass column %s.%s is NOT NULL: pass 1 cannot leave it NULL", c.Table, c.Column))
		case !reaches(all, e.Parent, e.Table):
			problems = append(problems, fmt.Sprintf("two-pass column %s.%s -> %s is neither self-referential nor on a cycle: it needs no second pass", c.Table, c.Column, e.Parent))
		}
	}

	for _, e := range remaining {
		if reaches(rest, e.Parent, e.Table) {
			kind := "on a cycle"
			if e.Parent == e.Table {
				kind = "self-referential"
			}
			problems = append(problems, fmt.Sprintf("%s.%s -> %s is %s and is not on the two-pass list", e.Table, e.Column, e.Parent, kind))
		}
	}

	pos := map[string]int{}
	for i, t := range loadOrder {
		pos[t] = i
	}
	for _, e := range remaining {
		child, ok := pos[e.Table]
		if !ok {
			continue // a table Restore does not load (sessions, reports, ...)
		}
		parent, ok := pos[e.Parent]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s.%s references %s, which Restore does not load", e.Table, e.Column, e.Parent))
		case e.Parent != e.Table && parent >= child:
			problems = append(problems, fmt.Sprintf("%s is loaded before %s, which %s.%s references", e.Table, e.Parent, e.Table, e.Column))
		}
	}
	sort.Strings(problems)
	return problems
}

func sectionTableOrder() []string {
	out := make([]string, len(loadSections))
	for i, s := range loadSections {
		out[i] = s.table
	}
	return out
}

// schemaForeignKeys reads the schema's foreign keys from pragma_foreign_key_list,
// one edge per referencing column. Composite keys come out as several rows with
// the same id, so the width is the count of rows sharing it.
func schemaForeignKeys(t *testing.T, pool interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) []fkEdge {
	t.Helper()
	rows, err := pool.QueryContext(context.Background(), `
		SELECT m.name, f."from", f."table",
		       (SELECT "notnull" FROM pragma_table_info(m.name) ti WHERE ti.name = f."from"),
		       (SELECT COUNT(*) FROM pragma_foreign_key_list(m.name) g WHERE g.id = f.id)
		FROM sqlite_schema m, pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name NOT LIKE 'goose_%'
		ORDER BY m.name, f."from"`)
	if err != nil {
		t.Fatalf("enumerate foreign keys: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var edges []fkEdge
	for rows.Next() {
		var e fkEdge
		var width int
		if err := rows.Scan(&e.Table, &e.Column, &e.Parent, &e.NotNull, &width); err != nil {
			t.Fatal(err)
		}
		e.Composite = width > 1
		edges = append(edges, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return edges
}

// covers: INV-BACKUP-19
func TestSchemaForeignKeys_EverySelfReferenceAndCycleIsTwoPass(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	edges := schemaForeignKeys(t, tdb.Pool)

	// A parser guard: the schema has dozens of foreign keys, and a query that
	// quietly returns none would pass everything below.
	if len(edges) < 60 {
		t.Fatalf("found %d foreign keys: the enumeration is broken", len(edges))
	}
	var sawSelf, sawCycle bool
	for _, e := range edges {
		sawSelf = sawSelf || (e.Table == "users" && e.Parent == "users")
		sawCycle = sawCycle || (e.Table == "households" && e.Parent == "users")
	}
	if !sawSelf || !sawCycle {
		t.Fatal("the enumeration did not find users -> users and households -> users")
	}

	for _, p := range checkTwoPassCoverage(edges, twoPassColumns, sectionTableOrder()) {
		t.Error(p)
	}
}

// A foreign key added to the real schema is caught: the DDL runs in a
// transaction that is rolled back, and the enumeration reads inside it.
//
// covers: INV-BACKUP-19
func TestSchemaForeignKeys_ANewSelfReferenceOrCycleIsCaught(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	cases := []struct {
		name, ddl, want string
	}{
		{"a self-reference", `ALTER TABLE assets ADD COLUMN replaced_by TEXT REFERENCES assets(id)`,
			"assets.replaced_by -> assets is self-referential"},
		{"a cycle through a child", `ALTER TABLE assets ADD COLUMN latest_snapshot_id TEXT REFERENCES asset_snapshots(id)`,
			"assets.latest_snapshot_id -> asset_snapshots is on a cycle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := tdb.Pool.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.ExecContext(context.Background(), tc.ddl); err != nil {
				t.Fatal(err)
			}
			problems := checkTwoPassCoverage(schemaForeignKeys(t, tx), twoPassColumns, sectionTableOrder())
			if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Errorf("problems = %v, want one containing %q", problems, tc.want)
			}
		})
	}
	// And the schema is back as it was.
	if problems := checkTwoPassCoverage(schemaForeignKeys(t, tdb.Pool), twoPassColumns, sectionTableOrder()); len(problems) != 0 {
		t.Errorf("the rolled-back DDL leaked: %v", problems)
	}
}

// covers: INV-BACKUP-19
func TestCheckTwoPassCoverage_DetectsWhatItGuards(t *testing.T) {
	// A small schema shaped like the real one: a household/user cycle, a
	// self-reference, and a child that points at both.
	base := []fkEdge{
		{Table: "households", Column: "created_by", Parent: "users"},
		{Table: "users", Column: "household_id", Parent: "households", NotNull: true},
		{Table: "users", Column: "created_by", Parent: "users"},
		{Table: "assets", Column: "household_id", Parent: "households", NotNull: true},
		{Table: "assets", Column: "created_by", Parent: "users"},
	}
	twoPass := []twoPassColumn{{"households", "created_by"}, {"users", "created_by"}}
	order := []string{"households", "users", "assets"}

	if got := checkTwoPassCoverage(base, twoPass, order); len(got) != 0 {
		t.Fatalf("the complete list is refused: %v", got)
	}

	t.Run("a self-reference that is not listed", func(t *testing.T) {
		edges := append(append([]fkEdge{}, base...), fkEdge{Table: "assets", Column: "replaced_by", Parent: "assets"})
		got := checkTwoPassCoverage(edges, twoPass, order)
		if len(got) != 1 || !strings.Contains(got[0], "assets.replaced_by -> assets is self-referential") {
			t.Errorf("got %v", got)
		}
	})

	t.Run("a three-table cycle that is not listed", func(t *testing.T) {
		edges := append(append([]fkEdge{}, base...),
			fkEdge{Table: "a", Column: "b_id", Parent: "b"},
			fkEdge{Table: "b", Column: "c_id", Parent: "c"},
			fkEdge{Table: "c", Column: "a_id", Parent: "a"})
		got := checkTwoPassCoverage(edges, twoPass, append(order, "a", "b", "c"))
		cyclic := 0
		for _, p := range got {
			if strings.Contains(p, "is on a cycle and is not on the two-pass list") {
				cyclic++
			}
		}
		if cyclic != 3 {
			t.Errorf("want the three edges of the cycle named, got %v", got)
		}
	})

	t.Run("the cycle's list entry removed", func(t *testing.T) {
		got := checkTwoPassCoverage(base, []twoPassColumn{{"users", "created_by"}}, order)
		if len(got) == 0 {
			t.Error("households -> users -> households with nothing listed passed")
		}
	})

	t.Run("a stale entry", func(t *testing.T) {
		got := checkTwoPassCoverage(base, append(twoPass, twoPassColumn{"assets", "gone"}), order)
		if len(got) != 1 || !strings.Contains(got[0], "stale") {
			t.Errorf("got %v", got)
		}
	})

	t.Run("an entry that needs no second pass", func(t *testing.T) {
		got := checkTwoPassCoverage(base, append(twoPass, twoPassColumn{"assets", "created_by"}), order)
		if len(got) != 1 || !strings.Contains(got[0], "needs no second pass") {
			t.Errorf("got %v", got)
		}
	})

	t.Run("a NOT NULL entry", func(t *testing.T) {
		got := checkTwoPassCoverage(base, append(twoPass, twoPassColumn{"users", "household_id"}), order)
		if len(got) != 1 || !strings.Contains(got[0], "NOT NULL") {
			t.Errorf("got %v", got)
		}
	})

	t.Run("a child loaded before its parent", func(t *testing.T) {
		got := checkTwoPassCoverage(base, twoPass, []string{"assets", "households", "users"})
		if len(got) == 0 {
			t.Error("assets before households passed")
		}
	})

	t.Run("a parent Restore does not load", func(t *testing.T) {
		got := checkTwoPassCoverage(base, twoPass, []string{"households", "assets"})
		if len(got) == 0 {
			t.Error("a parent that is never loaded passed")
		}
	})
}

// ---------------------------------------------------------------------------
// The reflection test that replaces "no column list to drift".
// ---------------------------------------------------------------------------

var (
	insertShape = regexp.MustCompile(`^INSERT INTO (\w+) \(([^)]*)\) VALUES \(([^)]*)\)$`)
	updateShape = regexp.MustCompile(`^UPDATE (\w+) SET (.*) WHERE id = \?1$`)
	placeholder = regexp.MustCompile(`^\?(\d+)$`)
)

func rowTypeOf(t *testing.T, section string) reflect.Type {
	t.Helper()
	h := reflect.TypeOf(HouseholdData{})
	for i := 0; i < h.NumField(); i++ {
		if jsonName(h.Field(i)) == section {
			ft := h.Field(i).Type
			if ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			return ft
		}
	}
	t.Fatalf("the envelope has no section %q", section)
	return nil
}

func splitList(s string) []string {
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// covers: INV-BACKUP-18
func TestLoadSections_MatchTheEnvelope(t *testing.T) {
	h := reflect.TypeOf(HouseholdData{})
	if h.NumField() != len(loadSections) {
		t.Fatalf("the envelope has %d sections and Restore loads %d: a section would be silently dropped", h.NumField(), len(loadSections))
	}
	for i, s := range loadSections {
		if got := jsonName(h.Field(i)); got != s.section {
			t.Errorf("section %d: the envelope has %q, Restore loads %q (the order is the file's, parents before children)", i, got, s.section)
		}
	}
}

// covers: INV-BACKUP-18
func TestLoadSections_EveryFieldReachesAStatement(t *testing.T) {
	for _, s := range loadSections {
		t.Run(s.section, func(t *testing.T) {
			rowType := rowTypeOf(t, s.section)
			fields := columnFields(rowType)
			deferred := map[string]bool{}
			for _, c := range twoPassFor(s.table) {
				deferred[c] = true
			}

			// The statement's own text: its column list and its placeholders.
			m := insertShape.FindStringSubmatch(s.insertStatement())
			if m == nil {
				t.Fatalf("unexpected insert statement shape: %s", s.insertStatement())
			}
			if m[1] != s.table {
				t.Errorf("inserts into %s, want %s", m[1], s.table)
			}
			cols, places := splitList(m[2]), splitList(m[3])
			if len(cols) != len(places) {
				t.Fatalf("%d columns, %d placeholders", len(cols), len(places))
			}
			bound := map[string]bool{}
			for i, c := range cols {
				pm := placeholder.FindStringSubmatch(places[i])
				if pm == nil || pm[1] != fmt.Sprint(i+1) {
					t.Errorf("column %s is bound by %q, want ?%d", c, places[i], i+1)
				}
				if bound[c] {
					t.Errorf("column %s is inserted twice", c)
				}
				bound[c] = true
				if _, ok := fields[c]; !ok {
					t.Errorf("the statement inserts %s, which %s has no field for", c, rowType.Name())
				}
				if deferred[c] {
					t.Errorf("%s is a two-pass column and must not be in pass 1's INSERT", c)
				}
			}

			// Every field of the row struct is bound by a placeholder, or set by
			// pass 2. A field that is neither never reaches the database.
			for name := range fields {
				if !bound[name] && !deferred[name] {
					t.Errorf("%s.%s is bound by no placeholder and is not set in pass 2", rowType.Name(), name)
				}
			}

			// Pass 2 sets the table's two-pass columns, only those.
			stmt := passTwoStatement(s.table)
			if len(deferred) == 0 {
				if stmt != "" {
					t.Errorf("a pass-2 statement for a table with no two-pass columns: %s", stmt)
				}
				return
			}
			um := updateShape.FindStringSubmatch(stmt)
			if um == nil || um[1] != s.table {
				t.Fatalf("unexpected pass-2 statement: %s", stmt)
			}
			var set []string
			for i, assign := range splitList(um[2]) {
				name, val, ok := strings.Cut(assign, " = ")
				if !ok || val != fmt.Sprintf("?%d", i+2) {
					t.Errorf("pass 2 assignment %q is not <column> = ?%d", assign, i+2)
				}
				set = append(set, name)
			}
			want := twoPassFor(s.table)
			if !reflect.DeepEqual(set, want) {
				t.Errorf("pass 2 sets %v, want exactly %v (updated_at is the report watermark's trigger)", set, want)
			}
			for name := range deferred {
				f, ok := fields[name]
				if !ok {
					t.Errorf("two-pass column %s.%s has no field", s.table, name)
				} else if rowType.Field(f).Type.Kind() != reflect.Pointer {
					t.Errorf("two-pass column %s.%s is not nullable in Go (pass 1 leaves it NULL)", s.table, name)
				}
			}
		})
	}
}

// covers: INV-BACKUP-18
func TestTwoPassColumns_AreOnLoadedTables(t *testing.T) {
	tables := map[string]bool{}
	for _, s := range loadSections {
		tables[s.table] = true
	}
	for _, c := range twoPassColumns {
		if !tables[c.Table] {
			t.Errorf("two-pass column %s.%s is on a table Restore does not load", c.Table, c.Column)
		}
	}
}

// ---------------------------------------------------------------------------
// The round trip: Backup, Restore, Backup (INV-BACKUP-10).
// ---------------------------------------------------------------------------

// restoredInstant is what a Restore leaves an instant as: stored at the
// millisecond (#1076, ADR-0060 R3), so the round trip declares the loss instead
// of hiding it. Two instants equal before the write are equal after it.
func restoredInstant(i dbtime.Instant) dbtime.Instant { return i.Truncated() }

var instantType = reflect.TypeOf(dbtime.Instant{})

// mapInstants applies fn to every dbtime.Instant under v.
func mapInstants(v reflect.Value, fn func(dbtime.Instant) dbtime.Instant) {
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == instantType {
			v.Set(reflect.ValueOf(fn(v.Interface().(dbtime.Instant))))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				mapInstants(v.Field(i), fn)
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			mapInstants(v.Index(i), fn)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			mapInstants(v.Elem(), fn)
		}
	}
}

// sectionRowsJSON is every section's rows as JSON, sorted: the exact content of
// a Backup, independent of row order.
func sectionRowsJSON(t *testing.T, d *HouseholdData) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, s := range loadSections {
		rows, err := sectionRows(d, s.section)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, r := range rows {
			b, err := json.Marshal(r.Interface())
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		sort.Strings(lines)
		out[s.section] = lines
	}
	return out
}

// expectedAfterRestore is d as a Restore leaves it: the same rows, every instant
// through restoredInstant.
func expectedAfterRestore(t *testing.T, d HouseholdData) HouseholdData {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var out HouseholdData
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	mapInstants(reflect.ValueOf(&out).Elem(), restoredInstant)
	return out
}

func requireSameBackup(t *testing.T, want, got *HouseholdData) {
	t.Helper()
	w, g := sectionRowsJSON(t, want), sectionRowsJSON(t, got)
	for _, s := range loadSections {
		if !reflect.DeepEqual(w[s.section], g[s.section]) {
			t.Errorf("section %s differs after the round trip:\n want %d rows\n  got %d rows", s.section, len(w[s.section]), len(g[s.section]))
			for i := 0; i < len(w[s.section]) && i < len(g[s.section]); i++ {
				if w[s.section][i] != g[s.section][i] {
					t.Errorf("first differing row:\n want %s\n  got %s", w[s.section][i], g[s.section][i])
					break
				}
			}
		}
	}
}

// restoreEnvelope sends env through the file path: marshalled, parsed, validated
// and committed, as Restore does.
func restoreEnvelope(pool *sql.DB, env *Envelope, caller Caller) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	parsed, err := Parse(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if _, err := Validate(parsed, caller); err != nil {
		return err
	}
	_, err = Commit(context.Background(), pool, parsed, caller)
	return err
}

// richHousehold is the demo Household (every position type, a second currency
// with its FX rates, closed and matured positions, tags, income, inflation)
// plus the rows no seed makes: a soft-deleted row, a Household with audit
// columns, and every two-pass column holding a value.
type richHousehold struct {
	h      *Handlers
	pool   *sql.DB
	owner  db.User
	member db.User
	caller Caller
}

func seedRichHousehold(t *testing.T, tdb *testutil.TestDB, name string) richHousehold {
	t.Helper()
	ctx := context.Background()
	q := db.New(tdb.Pool)

	household, err := q.CreateHousehold(ctx, db.CreateHouseholdParams{
		DisplayName: name, ReportingCurrency: "IDR", NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	if _, err := q.UpdateHouseholdSettings(ctx, db.UpdateHouseholdSettingsParams{
		ID: household.ID, DisplayName: household.DisplayName, ReportingCurrency: household.ReportingCurrency,
		MultiCurrencyEnabled: true, AssumedAnnualInflation: scaled.N4(decimal.RequireFromString("4.25")), Now: testutil.Now(),
	}); err != nil {
		t.Fatalf("household settings: %v", err)
	}
	owner, err := q.CreateLocalUser(ctx, db.CreateLocalUserParams{
		HouseholdID: household.ID, DisplayName: name, Email: strings.ToLower(name) + "-restore@balances.local",
		Locale: "en-GB", TimeZone: demoTimeZone, NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	member, err := q.CreateLocalUser(ctx, db.CreateLocalUserParams{
		HouseholdID: household.ID, DisplayName: "Alex", Email: strings.ToLower(name) + "-member@balances.local",
		Locale: "en-GB", TimeZone: demoTimeZone, CreatedBy: &owner.ID, NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	if err := seedDemoData(identity.WithUser(ctx, owner), tdb.Pool, owner.ID, member.ID); err != nil {
		t.Fatalf("seed demo data: %v", err)
	}

	// The audit cycle and a self-reference the seed does not set.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tdb.Pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE households SET created_by = ?2, updated_by = ?3 WHERE id = ?1`, household.ID, owner.ID, member.ID)
	exec(`UPDATE users SET updated_by = ?2 WHERE id = ?1`, member.ID, owner.ID)
	// The demo's terminations carry no close-row link, so give each snapshot table
	// one: a row naming a sibling snapshot of the same position as the one it displaced.
	for _, l := range []struct{ table, parent, position string }{
		{"asset_snapshots", "asset_id", "assets"},
		{"liability_snapshots", "liability_id", "liabilities"},
		{"receivable_snapshots", "receivable_id", "receivables"},
		{"investment_snapshots", "investment_id", "investments"},
	} {
		exec(fmt.Sprintf(`UPDATE %[1]s SET supersedes = (SELECT o.id FROM %[1]s o WHERE o.%[2]s = %[1]s.%[2]s AND o.id <> %[1]s.id ORDER BY o.id LIMIT 1)
			WHERE id = (SELECT s.id FROM %[1]s s JOIN %[3]s p ON p.id = s.%[2]s
			            WHERE p.household_id = ?1 AND EXISTS (SELECT 1 FROM %[1]s o WHERE o.%[2]s = s.%[2]s AND o.id <> s.id)
			            ORDER BY s.id LIMIT 1)`, l.table, l.parent, l.position), household.ID)
	}
	// A soft-deleted tag and a soft-deleted snapshot: the Recycle Bin (full fidelity).
	exec(`INSERT INTO tags (id, household_id, name, color, created_by, created_at, updated_by, updated_at, deleted_at)
		VALUES (?1, ?2, 'Gone', '#000000', ?3, ?4, ?3, ?4, ?4)`, uuid.New(), household.ID, owner.ID, testutil.Now())
	exec(`UPDATE asset_snapshots SET deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at, '+1 second')
		WHERE id = (SELECT s.id FROM asset_snapshots s JOIN assets a ON a.id = s.asset_id
		            WHERE a.household_id = ?1 AND s.deleted_at IS NULL ORDER BY s.id LIMIT 1)`, household.ID)

	return richHousehold{
		h:      New(tdb.Pool, "http://test.local", &stubIssuer{}, &stubNotifier{}, false, DemoConfig{}),
		pool:   tdb.Pool,
		owner:  owner,
		member: member,
		caller: Caller{HouseholdID: household.ID, UserID: owner.ID, Email: owner.Email},
	}
}

var (
	aliceTemplate testutil.Template
	aliceSeeded   richHousehold // set by aliceTemplate's fill
)

// richAlice is a database of the test's own holding seedRichHousehold's "Alice".
// The seed runs once for the package: every test that needs her starts from a copy.
func richAlice(t *testing.T) (*testutil.TestDB, richHousehold) {
	t.Helper()
	tdb := aliceTemplate.Copy(t, func(tdb *testutil.TestDB) { aliceSeeded = seedRichHousehold(t, tdb, "Alice") })
	alice := aliceSeeded
	alice.pool = tdb.Pool
	alice.h = New(tdb.Pool, "http://test.local", &stubIssuer{}, &stubNotifier{}, false, DemoConfig{})
	return tdb, alice
}

func (r richHousehold) export(t *testing.T) *Envelope {
	t.Helper()
	env, err := r.h.buildEnvelope(context.Background(), r.caller.HouseholdID, FidelityFull)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	return env
}

// twoPassValues counts, for each two-pass column, the rows of an export that
// hold a value in it.
func twoPassValues(t *testing.T, d *HouseholdData) map[twoPassColumn]int {
	t.Helper()
	out := map[twoPassColumn]int{}
	for _, c := range twoPassColumns {
		var section string
		for _, s := range loadSections {
			if s.table == c.Table {
				section = s.section
			}
		}
		rows, err := sectionRows(d, section)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			f := r.Field(columnFields(r.Type())[c.Column])
			if !f.IsNil() {
				out[c]++
			}
		}
	}
	return out
}

// requireNoForeignKeyViolations is PRAGMA foreign_key_check: no row anywhere
// names a parent that is not there. A Restore that loads parents after children,
// or an Erasure that leaves a child behind, fails this even where the statement
// that did it was accepted.
func requireNoForeignKeyViolations(t *testing.T, pool *sql.DB) {
	t.Helper()
	if n := rawCount(t, pool, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Errorf("PRAGMA foreign_key_check reports %d violations", n)
	}
}

func rawCount(t *testing.T, pool *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// covers: INV-BACKUP-10, INV-BACKUP-11
func TestRestore_RoundTripIsExact(t *testing.T) {
	t.Parallel()
	tdb, alice := richAlice(t)
	bob := seedRichHousehold(t, tdb, "Bob") // cross-tenant noise: must survive untouched

	before := alice.export(t)
	bobBefore := bob.export(t)

	// The test is only as strong as its data: every section is populated, every
	// two-pass column holds a value, there is a Recycle Bin, a second currency, and
	// instants that a millisecond store would change.
	for _, s := range loadSections {
		if s.section == "household" {
			continue
		}
		if len(sectionRowsJSON(t, &before.Household)[s.section]) == 0 {
			t.Errorf("the seed leaves section %s empty", s.section)
		}
	}
	values := twoPassValues(t, &before.Household)
	for _, c := range twoPassColumns {
		if values[c] == 0 {
			t.Errorf("the seed leaves %s.%s empty in every row", c.Table, c.Column)
		}
	}
	// The database stores instants at the millisecond (ADR-0060 R3), so an export
	// of it never carries finer ones; a Backup file from before the swap can. Give
	// the file one, so Restore's truncation (restoredInstant) is exercised rather
	// than assumed.
	if n := len(before.Household.AssetSnapshots); n > 0 {
		at := before.Household.AssetSnapshots[0].UpdatedAt
		before.Household.AssetSnapshots[0].UpdatedAt = dbtime.NewInstant(at.Time.Truncate(time.Millisecond).Add(123456 * time.Nanosecond))
	}
	var deleted, usd, subMillisecond int
	for _, a := range before.Household.AssetSnapshots {
		if a.DeletedAt.Valid {
			deleted++
		}
	}
	for _, f := range before.Household.FxRates {
		if f.Currency != before.Household.Household.ReportingCurrency {
			usd++
		}
	}
	probe := before.Household
	mapInstants(reflect.ValueOf(&probe).Elem(), func(i dbtime.Instant) dbtime.Instant {
		if i.Valid && !i.Time.Equal(i.Time.Truncate(time.Millisecond)) {
			subMillisecond++
		}
		return i
	})
	if deleted == 0 || usd == 0 || subMillisecond == 0 {
		t.Fatalf("the seed lacks a soft-deleted snapshot (%d), a second currency (%d) or a sub-millisecond instant (%d)", deleted, usd, subMillisecond)
	}

	// Restore's own export, through the file path.
	if err := restoreEnvelope(tdb.Pool, before, alice.caller); err != nil {
		t.Fatalf("restore: %v", err)
	}
	requireNoForeignKeyViolations(t, tdb.Pool)
	after := alice.export(t)
	want := expectedAfterRestore(t, before.Household)
	requireSameBackup(t, &want, &after.Household)

	// Backup, Restore, Backup again, and once more: nothing drifts.
	if err := restoreEnvelope(tdb.Pool, after, alice.caller); err != nil {
		t.Fatalf("second restore: %v", err)
	}
	requireSameBackup(t, &want, &alice.export(t).Household)

	t.Run("a different household is untouched", func(t *testing.T) {
		bobAfter := bob.export(t)
		requireSameBackup(t, &bobBefore.Household, &bobAfter.Household)
	})

	t.Run("a member of another household is refused, and nothing changes", func(t *testing.T) {
		if _, err := Validate(before, bob.caller); !errors.Is(err, ErrNotMemberOfBackup) {
			t.Fatalf("err = %v, want ErrNotMemberOfBackup", err)
		}
		requireSameBackup(t, &want, &alice.export(t).Household)
	})
}

// covers: INV-BACKUP-10, INV-BACKUP-11
func TestRestore_GoldenFixturesLoadAndRoundTrip(t *testing.T) {
	files := goldenFiles(t)
	if len(files) == 0 {
		t.Fatalf("no golden fixtures in %s", goldenDir)
	}
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			tdb := testutil.NewTestDB(t)
			alice := testutil.CreateHouseholdWithUser(t, db.New(tdb.Pool), "Alice") // goldenSub's member
			h := New(tdb.Pool, "http://test.local", &stubIssuer{}, &stubNotifier{}, false, DemoConfig{})
			caller := callerFrom(alice)

			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			env, err := Parse(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if _, err := Validate(env, caller); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if _, err := Commit(context.Background(), tdb.Pool, env, caller); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			first, err := h.buildEnvelope(context.Background(), env.Household.Household.ID, FidelityFull)
			if err != nil {
				t.Fatal(err)
			}
			for name, n := range env.Household.SectionCounts() {
				if got := first.Counts[name]; got != n {
					t.Errorf("section %s: the file has %d rows, the restored Household exports %d", name, n, got)
				}
			}

			caller.HouseholdID = env.Household.Household.ID
			if err := restoreEnvelope(tdb.Pool, first, caller); err != nil {
				t.Fatalf("restore of the restored export: %v", err)
			}
			second, err := h.buildEnvelope(context.Background(), env.Household.Household.ID, FidelityFull)
			if err != nil {
				t.Fatal(err)
			}
			want := expectedAfterRestore(t, first.Household)
			requireSameBackup(t, &want, &second.Household)
		})
	}
}

// covers: INV-BACKUP-10, INV-BACKUP-03
func TestRestore_KeepsBoundaryValuesExact(t *testing.T) {
	t.Parallel()
	_, alice := richAlice(t)
	env := alice.export(t)
	d := &env.Household

	// Boundaries a typed insert must not disturb: a zero, a negative, the largest
	// money the column holds, the finest rate it holds, a leap day, a year's last
	// day, and a first of month; a USD figure beside the reporting currency.
	maxMoney := decimal.RequireFromString("999999999999.9999")
	d.AssetSnapshots[0].Amount = scaled.N4(decimal.Zero)
	d.AssetSnapshots[1].Amount = scaled.N4(decimal.RequireFromString("-1234567.8901"))
	d.AssetSnapshots[2].Amount = scaled.N4(maxMoney)
	d.AssetSnapshots[2].Currency = "USD"
	leap := time.Date(2004, 2, 29, 0, 0, 0, 0, time.UTC)
	yearEnd := time.Date(1999, 12, 31, 0, 0, 0, 0, time.UTC)
	d.AssetSnapshots[0].YearMonth = dbtime.NewDate(time.Date(2004, 2, 1, 0, 0, 0, 0, time.UTC))
	d.AssetSnapshots[0].AsOfDate = dbtime.DatePtr(&leap)
	d.AssetSnapshots[1].AsOfDate = dbtime.DatePtr(&yearEnd)
	d.AssetSnapshots[1].YearMonth = dbtime.NewDate(time.Date(1999, 12, 1, 0, 0, 0, 0, time.UTC))
	d.FxRates[0].Rate = scaled.N8(decimal.RequireFromString("0.00001234"))
	d.FxRates[0].Currency = "USD"
	d.Income[0].Amount = scaled.N4(decimal.RequireFromString("0.0001"))

	if err := restoreEnvelope(alice.pool, env, alice.caller); err != nil {
		t.Fatalf("restore: %v", err)
	}
	got := alice.export(t)

	byID := map[uuid.UUID]db.AssetSnapshot{}
	for _, s := range got.Household.AssetSnapshots {
		byID[s.ID] = s
	}
	for i, wantAmount := range map[int]decimal.Decimal{0: decimal.Zero, 1: decimal.RequireFromString("-1234567.8901"), 2: maxMoney} {
		s := byID[d.AssetSnapshots[i].ID]
		if !s.Amount.Equal(wantAmount) || s.Amount.String() != wantAmount.String() {
			t.Errorf("snapshot %d amount = %s, want %s", i, s.Amount, wantAmount)
		}
	}
	if s := byID[d.AssetSnapshots[0].ID]; !s.YearMonth.Equal(d.AssetSnapshots[0].YearMonth.Time) || s.AsOfDate == nil || !s.AsOfDate.Equal(leap) {
		t.Errorf("leap-day snapshot = %v / %v", s.YearMonth, s.AsOfDate)
	}
	if s := byID[d.AssetSnapshots[1].ID]; s.AsOfDate == nil || !s.AsOfDate.Equal(yearEnd) {
		t.Errorf("year-end as_of_date = %v", s.AsOfDate)
	}
	if s := byID[d.AssetSnapshots[2].ID]; s.Currency != "USD" {
		t.Errorf("currency = %q", s.Currency)
	}

	want := expectedAfterRestore(t, *d)
	requireSameBackup(t, &want, &got.Household)
}

// covers: INV-BACKUP-19
func TestRestore_PassTwoLeavesUpdatedAtAlone(t *testing.T) {
	t.Parallel()
	_, alice := richAlice(t)
	env := alice.export(t)

	// Give every row that holds a two-pass value an updated_at that no clock
	// would produce, then restore: pass 2 writes those rows again, and the file's
	// updated_at must be what is left.
	marker := dbtime.NewInstant(time.Date(2001, 2, 3, 4, 5, 6, 789012000, time.UTC))
	marked := 0
	for _, c := range twoPassColumns {
		for _, s := range loadSections {
			if s.table != c.Table {
				continue
			}
			rows, err := sectionRows(&env.Household, s.section)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				fields := columnFields(r.Type())
				if r.Field(fields[c.Column]).IsNil() {
					continue
				}
				r.Field(fields["updated_at"]).Set(reflect.ValueOf(marker))
				marked++
			}
		}
	}
	if marked < len(twoPassColumns) {
		t.Fatalf("only %d rows hold a two-pass value", marked)
	}

	if err := restoreEnvelope(alice.pool, env, alice.caller); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, c := range twoPassColumns {
		moved := rawCount(t, alice.pool,
			fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s IS NOT NULL AND updated_at <> ?1`, c.Table, c.Column), restoredInstant(marker))
		if moved != 0 {
			t.Errorf("%s.%s: %d rows holding a value have a moved updated_at", c.Table, c.Column, moved)
		}
	}
	want := expectedAfterRestore(t, env.Household)
	requireSameBackup(t, &want, &alice.export(t).Household)
}

// covers: INV-BACKUP-09
func TestRestore_APassTwoFailureRollsEverythingBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		poison func(d *HouseholdData, nowhere uuid.UUID)
	}{
		{"a snapshot's supersedes names no row", func(d *HouseholdData, x uuid.UUID) {
			for i := range d.AssetSnapshots {
				if d.AssetSnapshots[i].Supersedes != nil {
					d.AssetSnapshots[i].Supersedes = &x
					return
				}
			}
			d.AssetSnapshots[0].Supersedes = &x
		}},
		{"a user's created_by names no row", func(d *HouseholdData, x uuid.UUID) {
			for i := range d.Users {
				if d.Users[i].CreatedBy != nil {
					d.Users[i].CreatedBy = &x
					return
				}
			}
			d.Users[0].CreatedBy = &x
		}},
		{"a Household's updated_by names no row", func(d *HouseholdData, x uuid.UUID) { d.Household.UpdatedBy = &x }},
		{"an investment's rolled_from names no row", func(d *HouseholdData, x uuid.UUID) { d.Investments[0].RolledFromInvestmentID = &x }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tdb, alice := richAlice(t)
			env := alice.export(t)
			hid := alice.caller.HouseholdID

			counts := func() []int {
				var out []int
				for _, s := range loadSections {
					q := fmt.Sprintf(`SELECT COUNT(*) FROM %s`, s.table)
					out = append(out, rawCount(t, tdb.Pool, q))
				}
				return out
			}
			before := counts()
			beforeUpdated := rawCount(t, tdb.Pool, `SELECT COUNT(*) FROM users WHERE household_id = ?1 AND updated_by IS NOT NULL`, hid)

			tc.poison(&env.Household, uuid.New())
			raw, _ := json.Marshal(env)
			parsed, err := Parse(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Commit(context.Background(), tdb.Pool, parsed, alice.caller); err == nil {
				t.Fatal("Commit succeeded, want a foreign-key failure in pass 2")
			}

			if after := counts(); !reflect.DeepEqual(before, after) {
				t.Errorf("row counts after the failed Restore = %v, want %v (the wipe must have rolled back)", after, before)
			}
			if got := rawCount(t, tdb.Pool, `SELECT COUNT(*) FROM users WHERE household_id = ?1 AND updated_by IS NOT NULL`, hid); got != beforeUpdated {
				t.Errorf("users with updated_by = %d, want %d", got, beforeUpdated)
			}
		})
	}
}
