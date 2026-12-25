package httperr

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The HTTP layer's decimals are range-checked by validator tags, so the guard is
// structural: every decimal field a handler package declares with a JSON name
// must carry money, dec8 or purity, unless it is one of the two rates whose own
// business rule (-100 < x <= 1000, the annual-to-monthly conversion) is already
// tighter than the column. A new request field with no tag would reach the
// database with only Postgres' 16-digit column between it and a 500.
//
// covers: INV-CONTRACT-06
func TestEveryHandlerDecimalCarriesARangeTag(t *testing.T) {
	handlerPkgs := discoverHandlerPackages(t)
	// pkg.field: bounded by its own business rule, tighter than numeric(9,4).
	// Packages that mount routes but accept no decimal in a request body: reports
	// only serialises materialised figures (bounded by checkReportFigures), backup
	// restores through validateDecimals against scaled.Columns, the rest are
	// plumbing.
	notRequestBodies := map[string]bool{
		"reports": true, "backup": true, "httpserver": true, "httpmove": true, "httpundo": true,
	}
	own := map[string]bool{
		"inflationrates.rate":           true,
		"auth.assumed_annual_inflation": true,
	}

	seen := 0
	for _, pkg := range handlerPkgs {
		if notRequestBodies[pkg] {
			continue
		}
		dir := filepath.Join("..", pkg)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				st, ok := n.(*ast.StructType)
				if !ok {
					return true
				}
				for _, f := range st.Fields.List {
					if f.Tag == nil || !isDecimal(f.Type) {
						continue
					}
					tag := reflect.StructTag(strings.Trim(f.Tag.Value, "`"))
					jsonName := strings.SplitN(tag.Get("json"), ",", 2)[0]
					if jsonName == "" || jsonName == "-" {
						continue
					}
					seen++
					if own[pkg+"."+jsonName] {
						continue
					}
					if !hasRangeTag(tag.Get("validate")) {
						t.Errorf("%s/%s: decimal field %q has no money|dec8|purity validate tag", pkg, name, jsonName)
					}
				}
				return true
			})
		}
	}
	// The discovery must still find the groups that carry the bulk of the fields.
	for _, want := range []string{"assets", "investments", "liabilities", "receivables", "income", "fxrates"} {
		if !contains(handlerPkgs, want) {
			t.Errorf("handler discovery missed %q (found %v)", want, handlerPkgs)
		}
	}
	if seen < 50 {
		t.Errorf("the guard saw only %d decimal fields; the scan is broken", seen)
	}
}

// discoverHandlerPackages is every sibling package that mounts chi routes, so a
// new handler package is guarded the day it appears rather than the day someone
// remembers to list it.
func discoverHandlerPackages(t *testing.T) []string {
	t.Helper()
	dirs, err := os.ReadDir("..")
	if err != nil {
		t.Fatalf("read internal/: %v", err)
	}
	var pkgs []string
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, err := filepath.Glob(filepath.Join("..", d.Name(), "*.go"))
		if err != nil {
			t.Fatalf("glob %s: %v", d.Name(), err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			imports := false
			for _, imp := range file.Imports {
				if strings.HasPrefix(strings.Trim(imp.Path.Value, `"`), "github.com/go-chi/chi") {
					imports = true
				}
			}
			if imports {
				pkgs = append(pkgs, d.Name())
				break
			}
		}
	}
	return pkgs
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func isDecimal(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "decimal" && sel.Sel.Name == "Decimal"
}

func hasRangeTag(validate string) bool {
	for _, part := range strings.Split(validate, ",") {
		if _, ok := rangeTags[part]; ok {
			return true
		}
	}
	return false
}
