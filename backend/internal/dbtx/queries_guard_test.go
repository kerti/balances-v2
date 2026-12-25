package dbtx_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The guards below keep the database's clock and id generator out of every
// executable query (ADR-0060 R2). SQLite has neither a transaction clock nor an id
// generator worth trusting: a query that reads the database's time would stamp a
// row with a different instant than the rest of its unit of work, which the
// cascade-undo queries and `archivedWith` cannot tolerate. The baseline carries
// no such DEFAULT, so an INSERT that forgets an id or an instant fails NOT NULL
// instead of silently using one.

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
	banned := regexp.MustCompile(`(?i)\bnow\s*\(|\bcurrent_(date|time|timestamp)\b|\blocaltime(stamp)?\b|\b(clock|statement|transaction)_timestamp\s*\(|\bgen_random_uuid\s*\(|\buuid_generate\w*\s*\(|\brandom(blob)?\s*\(|\b(unixepoch|julianday)\s*\(\s*\)|'(now|today|tomorrow|yesterday)'`)
	for name, sql := range queryFiles(t) {
		for _, m := range banned.FindAllStringIndex(sql, -1) {
			line := strings.Count(sql[:m[0]], "\n") + 1
			t.Errorf("%s:%d: %q asks the database for the time or an id; take it as a parameter (dbtx)", name, line, sql[m[0]:m[1]])
		}
	}
}

var insertColumns = regexp.MustCompile(`(?is)INSERT INTO (\w+)\s*\(([^)]*)\)`)

// The baseline has no DEFAULT that asks the database for the time or an id, so
// the unit of work's clock and Go's uuid are the only sources a row can get them
// from (the Postgres chain's DEFAULT now() / gen_random_uuid() went with the
// squash, R8).
//
// covers: INV-SOFT-DELETE-14
func TestBaseline_HasNoClockOrIDDefaults(t *testing.T) {
	paths, err := filepath.Glob("../migrations/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	banned := regexp.MustCompile(`(?i)DEFAULT\s*\(?[^,\n]*(now|current_(date|time|timestamp)|random|uuid)`)
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for n, l := range strings.Split(string(b), "\n") {
			if banned.MatchString(stripComments(l)) {
				t.Errorf("%s:%d: %q defaults a column to the database's clock or an id generator", filepath.Base(p), n+1, strings.TrimSpace(l))
			}
		}
	}
}

// Every INSERT names its columns, and there are enough of them that the parser
// is plainly reading the files.
//
// covers: INV-SOFT-DELETE-14
func TestQueries_EveryInsertNamesItsColumns(t *testing.T) {
	inserts := 0
	for name, sql := range queryFiles(t) {
		if got := strings.Count(strings.ToUpper(sql), "INSERT INTO"); got != len(insertColumns.FindAllString(sql, -1)) {
			t.Errorf("%s: an INSERT does not name its columns, so its values cannot be checked against the schema", name)
		}
		inserts += len(insertColumns.FindAllString(sql, -1))
	}
	if inserts < 30 {
		t.Fatalf("found only %d INSERT statements: the parser is broken", inserts)
	}
}

// sqlc numbers a named parameter in the order the statement names them, but a
// slice (IN (sqlc.slice('ids'))) is expanded at run time into as many
// placeholders as the slice is long, so a scalar named AFTER a slice is bound to
// the wrong position and the query silently filters on the wrong value (ADR-0060
// slice 0 finding). Every query keeps its scalars ahead of its slice.
//
// covers: INV-INTEGRITY-09
func TestQueries_NoScalarParameterFollowsASlice(t *testing.T) {
	slice := regexp.MustCompile(`sqlc\.slice\(`)
	param := regexp.MustCompile(`sqlc\.n?arg\(|\?\d+`)
	statements := 0
	for name, sql := range queryFiles(t) {
		for _, stmt := range regexp.MustCompile(`(?s);`).Split(sql, -1) {
			loc := slice.FindStringIndex(stmt)
			if loc == nil {
				continue
			}
			statements++
			if after := param.FindStringIndex(stmt[loc[1]:]); after != nil {
				line := strings.Count(sql[:strings.Index(sql, stmt)+loc[1]+after[0]], "\n") + 1
				t.Errorf("%s:%d: a scalar parameter follows a sqlc.slice in the same statement; put the slice last", name, line)
			}
		}
	}
	if statements < 20 {
		t.Fatalf("found only %d statements with a slice: the parser is broken", statements)
	}
}

// sqlc reads a query file as bytes and tracks its statements by offset: a
// non-ASCII character (an em dash in a comment) shifts every later statement's
// text and garbles it (ADR-0060 slice 0 finding). The query files are pure ASCII.
//
// covers: INV-INTEGRITY-09
func TestQueries_FilesArePureASCII(t *testing.T) {
	paths, err := filepath.Glob("../../queries/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no query files found: %v", err)
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		line := 1
		for _, c := range b {
			if c == '\n' {
				line++
			}
			if c >= 0x80 {
				t.Errorf("%s:%d: non-ASCII byte 0x%x; sqlc offsets drift after it", filepath.Base(p), line, c)
				break
			}
		}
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
