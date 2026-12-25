package db_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// sqlc does not run a query against SQLite: it parses it with its own grammar,
// which accepts some text SQLite refuses (a parenthesised column list after a
// derived table, a RETURNING in the wrong place) and mis-reads the rest. So the
// build can be green while a statement fails at run time with `near "(": syntax
// error`. This test closes that gap: every generated query is prepared against
// the migrated baseline, which checks the syntax, every table and every column
// name, with no data and no arguments (ADR-0060 slice 0 finding).
//
// covers: INV-INTEGRITY-09
func TestEveryGeneratedQueryPreparesAgainstTheBaseline(t *testing.T) {
	pool := testutil.NewTestDB(t).Pool
	ctx := context.Background()

	files, err := filepath.Glob("*.sql.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no generated query files: %v", err)
	}
	constant := regexp.MustCompile("(?s)const (\\w+) = `(.*?)`")
	slice := regexp.MustCompile(`/\*SLICE:\w+\*/\?`)

	prepared := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range constant.FindAllStringSubmatch(string(b), -1) {
			name, query := m[1], m[2]
			if !strings.HasPrefix(strings.TrimSpace(query), "-- name:") {
				continue
			}
			query = slice.ReplaceAllString(query, "?")
			stmt, err := pool.PrepareContext(ctx, query)
			if err != nil {
				t.Errorf("%s: %s does not prepare: %v", f, name, err)
				continue
			}
			_ = stmt.Close()
			prepared++
		}
	}
	// One generated constant per `-- name:` in the query files; a parser that finds
	// fewer would pass vacuously.
	want := 0
	sources, _ := filepath.Glob("../../queries/*.sql")
	for _, f := range sources {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want += strings.Count("\n"+string(b), "\n-- name:")
	}
	if want < 250 || prepared != want {
		t.Fatalf("prepared %d queries, the query files declare %d: the extraction is broken", prepared, want)
	}
}
