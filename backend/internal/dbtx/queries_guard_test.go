package dbtx_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The guards below keep the database's clock and id generator out of every
// executable query (ADR-0060 R2). Slice 6 swaps the engine, and SQLite has
// neither: a query that still reads now() or leans on a column default would
// pass here and break there, and on Postgres it would stamp a row with a
// different instant than the rest of its unit of work, which the cascade-undo
// queries and `archivedWith` cannot tolerate. The migrations keep their
// DEFAULT now() / gen_random_uuid() (the squash drops them); the queries must
// not rely on them.

func queryFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("../../queries/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no query files found: %v", err)
	}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = stripComments(string(b))
	}
	return out
}

func stripComments(sql string) string {
	lines := strings.Split(sql, "\n")
	for i, l := range lines {
		if k := strings.Index(l, "--"); k >= 0 {
			lines[i] = l[:k]
		}
	}
	return strings.Join(lines, "\n")
}

// covers: INV-SOFT-DELETE-14
func TestQueries_NeverReadTheDatabaseClockOrGenerateIDs(t *testing.T) {
	banned := regexp.MustCompile(`(?i)\bnow\s*\(|\bcurrent_(date|time|timestamp)\b|\blocaltime(stamp)?\b|\b(clock|statement|transaction)_timestamp\s*\(|\bgen_random_uuid\s*\(|\buuid_generate\w*\s*\(|'(now|today|tomorrow|yesterday)'`)
	for name, sql := range queryFiles(t) {
		for _, m := range banned.FindAllStringIndex(sql, -1) {
			line := strings.Count(sql[:m[0]], "\n") + 1
			t.Errorf("%s:%d: %q asks the database for the time or an id; take it as a parameter (dbtx)", name, line, sql[m[0]:m[1]])
		}
	}
}

var (
	createTable   = regexp.MustCompile(`(?s)CREATE TABLE (?:public\.)?(\w+) \((.*?)\n\);`)
	defaultedCol  = regexp.MustCompile(`(?im)^\s+(\w+)\s+[^,\n]*DEFAULT\s+(?:now\(\)|gen_random_uuid\(\))`)
	insertColumns = regexp.MustCompile(`(?is)INSERT INTO (\w+)\s*\(([^)]*)\)`)
)

// defaultedColumns reads, from the migrations, every column whose value the
// database would fill in on its own (DEFAULT now() or gen_random_uuid()).
func defaultedColumns(t *testing.T) map[string][]string {
	t.Helper()
	paths, err := filepath.Glob("../migrations/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	out := map[string][]string{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, tbl := range createTable.FindAllStringSubmatch(string(b), -1) {
			for _, col := range defaultedCol.FindAllStringSubmatch(tbl[2], -1) {
				out[tbl[1]] = append(out[tbl[1]], col[1])
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("found no defaulted columns in the migrations: the parser is broken")
	}
	return out
}

// covers: INV-SOFT-DELETE-14
func TestQueries_EveryInsertSuppliesWhatTheDatabaseWouldDefault(t *testing.T) {
	defaults := defaultedColumns(t)
	inserts := 0
	for name, sql := range queryFiles(t) {
		for _, m := range insertColumns.FindAllStringSubmatch(sql, -1) {
			inserts++
			table, cols := m[1], map[string]bool{}
			for _, c := range strings.Split(m[2], ",") {
				cols[strings.ToLower(strings.TrimSpace(c))] = true
			}
			for _, want := range defaults[table] {
				if !cols[want] {
					t.Errorf("%s: INSERT INTO %s leaves %s to a database default; supply it (id from uuid.New(), instants from the unit of work's clock)", name, table, want)
				}
			}
		}
	}
	if inserts < 30 {
		t.Fatalf("found only %d INSERT statements: the parser is broken", inserts)
	}
}

var orderBy = regexp.MustCompile(`(?is)ORDER BY\s+(.*?)\s*(?:\bLIMIT\b|;|\)|$)`)

// covers: INV-SOFT-DELETE-14
func TestQueries_OrderByAnInstantEndsWithAnIDTieBreak(t *testing.T) {
	instant := regexp.MustCompile(`(?i)\b\w*_at\b`)
	tie := regexp.MustCompile(`(?i)^(\w+\.)?id$|^invitation_id$`)
	suffix := regexp.MustCompile(`(?i)\s+(asc|desc|nulls\s+(first|last))\b`)
	checked := 0
	for name, sql := range queryFiles(t) {
		for _, m := range orderBy.FindAllStringSubmatchIndex(sql, -1) {
			clause := sql[m[2]:m[3]]
			if !instant.MatchString(clause) {
				continue
			}
			checked++
			terms := strings.Split(clause, ",")
			last := strings.TrimSpace(suffix.ReplaceAllString(terms[len(terms)-1], ""))
			if !tie.MatchString(last) {
				line := strings.Count(sql[:m[0]], "\n") + 1
				t.Errorf("%s:%d: ORDER BY %s names an instant but does not end in an id tie-break (equal instants are ordinary, ADR-0060 R2)", name, line, strings.TrimSpace(clause))
			}
		}
	}
	if checked < 15 {
		t.Fatalf("checked only %d instant orderings: the parser is broken", checked)
	}
}
