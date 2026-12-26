package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/httperr"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// fileJSON is env as the JSON object a file holds, for a test to tamper with.
func fileJSON(t *testing.T, env *Envelope) map[string]any {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// firstRow is row 0 of a section of a decoded file, whether the section is an
// array or (the household) one object.
func firstRow(t *testing.T, doc map[string]any, section string) map[string]any {
	t.Helper()
	h := doc["household"].(map[string]any)
	switch v := h[section].(type) {
	case []any:
		if len(v) == 0 {
			t.Fatalf("section %s is empty", section)
		}
		return v[0].(map[string]any)
	case map[string]any:
		return v
	}
	t.Fatalf("section %s not found", section)
	return nil
}

func parseDoc(t *testing.T, doc map[string]any) (*Envelope, error) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(bytes.NewReader(raw))
}

// covers: INV-BACKUP-20
func TestValidate_refusesARowThatOmitsAKey(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	alice := seedRichHousehold(t, tdb, "Alice")
	good := alice.export(t)

	refuse := func(t *testing.T, doc map[string]any) *MissingKeyRefusal {
		t.Helper()
		env, err := parseDoc(t, doc)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		_, err = Validate(env, alice.caller)
		var ref *MissingKeyRefusal
		if !errors.As(err, &ref) {
			t.Fatalf("Validate = %v, want a MissingKeyRefusal", err)
		}
		if !errors.Is(err, ErrValidationFailed) {
			t.Errorf("a refusal must be an ErrValidationFailed")
		}
		return ref
	}
	accept := func(t *testing.T, doc map[string]any) {
		t.Helper()
		env, err := parseDoc(t, doc)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if _, err := Validate(env, alice.caller); err != nil {
			t.Fatalf("Validate: %v", err)
		}
	}

	t.Run("the file as exported is accepted", func(t *testing.T) {
		accept(t, fileJSON(t, good))
	})

	t.Run("a snapshot without its amount names the section, row and field", func(t *testing.T) {
		doc := fileJSON(t, good)
		delete(firstRow(t, doc, "asset_snapshots"), "amount")
		ref := refuse(t, doc)
		if ref.Section != "asset_snapshots" || ref.Row != 1 || ref.Field != "amount" {
			t.Errorf("refusal = %+v", *ref)
		}
	})

	t.Run("a null is as missing as an absent key", func(t *testing.T) {
		doc := fileJSON(t, good)
		firstRow(t, doc, "asset_snapshots")["amount"] = nil
		if ref := refuse(t, doc); ref.Field != "amount" {
			t.Errorf("refusal = %+v", *ref)
		}
	})

	t.Run("the row number counts from one and is the row that is short", func(t *testing.T) {
		doc := fileJSON(t, good)
		rows := doc["household"].(map[string]any)["asset_snapshots"].([]any)
		delete(rows[len(rows)-1].(map[string]any), "currency")
		ref := refuse(t, doc)
		if ref.Row != len(rows) || ref.Field != "currency" {
			t.Errorf("refusal = %+v, want row %d currency", *ref, len(rows))
		}
	})

	t.Run("a Household row that is not there at all is refused", func(t *testing.T) {
		doc := fileJSON(t, good)
		delete(doc["household"].(map[string]any), "household")
		if ref := refuse(t, doc); ref.Section != "household" {
			t.Errorf("refusal = %+v", *ref)
		}
	})

	t.Run("a present zero and a present empty string are values, not omissions", func(t *testing.T) {
		doc := fileJSON(t, good)
		firstRow(t, doc, "asset_snapshots")["amount"] = "0"
		firstRow(t, doc, "tags")["name"] = ""
		firstRow(t, doc, "income")["amount"] = "0"
		accept(t, doc)
	})

	t.Run("a nullable key may be left out", func(t *testing.T) {
		doc := fileJSON(t, good)
		delete(firstRow(t, doc, "asset_snapshots"), "description")
		delete(firstRow(t, doc, "asset_snapshots"), "deleted_at")
		delete(firstRow(t, doc, "asset_snapshots"), "supersedes")
		accept(t, doc)
	})

	// A key a transform backfills may be missing from a file older than the
	// version that added its column, and from no other.
	for _, tc := range []struct {
		section, field string
		introduced     int
	}{
		{"bonds", "coupon_disposition", 2},
		{"household", "assumed_annual_inflation", 3},
		{"assets", "entry_type", 4},
		{"liabilities", "entry_type", 4},
		{"receivables", "entry_type", 4},
		{"investments", "entry_type", 4},
	} {
		t.Run(tc.section+"."+tc.field, func(t *testing.T) {
			old := fileJSON(t, good)
			delete(firstRow(t, old, tc.section), tc.field)
			old["format_version"] = tc.introduced - 1
			env, err := parseDoc(t, old)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if _, err := Validate(env, alice.caller); err != nil {
				t.Errorf("a v%d file without %s.%s must be accepted: %v", tc.introduced-1, tc.section, tc.field, err)
			}

			current := fileJSON(t, good)
			delete(firstRow(t, current, tc.section), tc.field)
			current["format_version"] = tc.introduced
			if ref := refuse(t, current); ref.Section != tc.section || ref.Field != tc.field {
				t.Errorf("refusal = %+v", *ref)
			}
		})
	}

	t.Run("an old file is not excused a key that is not backfilled", func(t *testing.T) {
		doc := fileJSON(t, good)
		delete(firstRow(t, doc, "asset_snapshots"), "amount")
		doc["format_version"] = 1
		_ = refuse(t, doc)
	})
}

// A refused Restore changes nothing: the file is refused before the wipe on both
// the preview and the commit (raw COUNT(*)), and the wire names the place, never
// a value. The same file with the key restored, or with a present zero, restores.
//
// covers: INV-BACKUP-20, INV-BACKUP-09
func TestRestoreEndpoints_refusesAMissingKeyBeforeAnyWipe(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	aliceCtx := identity.WithUser(context.Background(), alice)
	seedHousehold(aliceCtx, t, tdb.Pool, alice)
	h := New(tdb.Pool, "http://test.local", &stubIssuer{}, &stubNotifier{}, false, DemoConfig{})

	const snapshots = `SELECT COUNT(*) FROM asset_snapshots`
	const assets = `SELECT COUNT(*) FROM assets`
	beforeSnapshots, beforeAssets := rawCount(t, tdb.Pool, snapshots), rawCount(t, tdb.Pool, assets)
	if beforeSnapshots == 0 || beforeAssets == 0 {
		t.Fatalf("the seeded household must have rows to lose, got %d snapshots %d assets", beforeSnapshots, beforeAssets)
	}

	var doc map[string]any
	if err := json.Unmarshal(gunzip(t, exportBytes(aliceCtx, t, h)), &doc); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	row := doc["household"].(map[string]any)["asset_snapshots"].([]any)[0].(map[string]any)
	delete(row, "amount")
	tampered, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	file := gzipBytes(t, tampered)

	for _, step := range []struct {
		name string
		fn   http.HandlerFunc
		path string
	}{
		{"preview", h.handleRestorePreview, "/api/backup/restore/preview"},
		{"commit", h.handleRestoreCommit, "/api/backup/restore/commit"},
	} {
		t.Run(step.name, func(t *testing.T) {
			rec := postBackup(aliceCtx, t, step.fn, step.path, file)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
			}
			var env httperr.Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			want := map[string]any{"section": "asset_snapshots", "row": float64(1), "field": "amount"}
			if env.Code != httperr.CodeBackupFieldMissing || !reflect.DeepEqual(env.Args, want) {
				t.Errorf("envelope = %+v, want %s with args %v", env, httperr.CodeBackupFieldMissing, want)
			}
			if got := rawCount(t, tdb.Pool, snapshots); got != beforeSnapshots {
				t.Errorf("asset_snapshots: want %d (untouched), got %d", beforeSnapshots, got)
			}
			if got := rawCount(t, tdb.Pool, assets); got != beforeAssets {
				t.Errorf("assets: want %d (untouched), got %d", beforeAssets, got)
			}
		})
	}

	row["amount"] = "0"
	zero, _ := json.Marshal(doc)
	rec := postBackup(aliceCtx, t, h.handleRestoreCommit, "/api/backup/restore/commit", gzipBytes(t, zero))
	if rec.Code != http.StatusOK {
		t.Fatalf("a present zero must restore: status %d, body=%s", rec.Code, rec.Body.String())
	}
	if n := rawCount(t, tdb.Pool, `SELECT COUNT(*) FROM asset_snapshots WHERE amount = 0`); n != 1 {
		t.Errorf("snapshots holding the restored zero = %d, want 1", n)
	}
}

func TestWriteRestoreErr_missingKeyShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeRestoreErr(rec, &MissingKeyRefusal{Section: "golds", Row: 2, Field: "purity"})
	var got httperr.Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	want := map[string]any{"section": "golds", "row": float64(2), "field": "purity"}
	if rec.Code != http.StatusUnprocessableEntity || got.Code != httperr.CodeBackupFieldMissing || !reflect.DeepEqual(got.Args, want) {
		t.Errorf("status %d envelope %+v, want 422 %s %v", rec.Code, got, httperr.CodeBackupFieldMissing, want)
	}
}

// ---------------------------------------------------------------------------
// The required set cannot drift from the schema.
// ---------------------------------------------------------------------------

// requiredKeyProblems compares, for every section Restore loads, the keys a row
// must carry with the table's NOT NULL columns, read from pragma_table_info.
func requiredKeyProblems(t *testing.T, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	var problems []string
	for _, s := range loadSections {
		rows, err := q.QueryContext(context.Background(),
			`SELECT name FROM pragma_table_info(?1) WHERE "notnull" = 1`, s.table)
		if err != nil {
			t.Fatal(err)
		}
		notNull := map[string]bool{}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			notNull[c] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		if len(notNull) == 0 {
			t.Fatalf("%s: no NOT NULL columns found: the enumeration is broken", s.table)
		}
		problems = append(problems, compareRequired(s.table, notNull, requiredKeys(sectionRowType(s.section)))...)
	}
	sort.Strings(problems)
	return problems
}

// compareRequired is the comparison itself, apart from where the NOT NULL set
// came from.
func compareRequired(table string, notNull map[string]bool, keys []string) []string {
	var problems []string
	required := map[string]bool{}
	for _, k := range keys {
		required[k] = true
	}
	for c := range notNull {
		if !required[c] {
			problems = append(problems, table+"."+c+" is NOT NULL and no key of its row is required")
		}
	}
	for k := range required {
		if !notNull[k] {
			problems = append(problems, table+"."+k+" is required of a row but its column is nullable")
		}
	}
	return problems
}

// covers: INV-BACKUP-20
func TestRequiredKeys_matchTheSchema(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	for _, p := range requiredKeyProblems(t, tdb.Pool) {
		t.Error(p)
	}
}

// A NOT NULL column added to the real schema (in a transaction that is rolled
// back) is caught, and so is a nullable one that would be required in error.
//
// covers: INV-BACKUP-20
func TestRequiredKeys_aNewColumnIsCaught(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	for _, tc := range []struct{ name, ddl, want string }{
		{"a NOT NULL column", `ALTER TABLE tags ADD COLUMN shade TEXT NOT NULL DEFAULT 'x'`, "tags.shade is NOT NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := tdb.Pool.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.ExecContext(context.Background(), tc.ddl); err != nil {
				t.Fatal(err)
			}
			got := strings.Join(requiredKeyProblems(t, tx), "\n")
			if !strings.Contains(got, tc.want) {
				t.Errorf("problems = %q, want one containing %q", got, tc.want)
			}
		})
	}
	if p := requiredKeyProblems(t, tdb.Pool); len(p) != 0 {
		t.Errorf("the rolled-back DDL leaked: %v", p)
	}
}

// SQLite has no ALTER COLUMN, so a column that stops being NOT NULL cannot be
// staged in the live schema inside a rolled-back transaction as it could be on
// Postgres; the comparison is exercised directly for that direction.
//
// covers: INV-BACKUP-20
func TestCompareRequired_aRequiredKeyOverANullableColumnIsCaught(t *testing.T) {
	got := compareRequired("tags", map[string]bool{"id": true}, []string{"id", "color"})
	if len(got) != 1 || !strings.Contains(got[0], "tags.color is required of a row but its column is nullable") {
		t.Errorf("problems = %v, want the nullable required column named", got)
	}
	if got := compareRequired("tags", map[string]bool{"id": true, "color": true}, []string{"id", "color"}); len(got) != 0 {
		t.Errorf("an agreeing pair reported %v", got)
	}
}

// The sections and fields a Restore can name as missing, for the frontend to
// carry a label for each (BACKUP_SECTION / BACKUP_FIELD in errors.json).
const requiredFieldsFile = "../../../frontend/src/lib/backupRequiredFields.json"

func requiredFields() []sectionField {
	var out []sectionField
	for _, s := range loadSections {
		for _, k := range requiredKeys(sectionRowType(s.section)) {
			out = append(out, sectionField{s.section, k})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Section != out[j].Section {
			return out[i].Section < out[j].Section
		}
		return out[i].Field < out[j].Field
	})
	return out
}

// covers: INV-BACKUP-20
func TestBackupRequiredFields_matchTheFrontendList(t *testing.T) {
	want, err := json.MarshalIndent(requiredFields(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv("BALANCES_UPDATE_BACKUP_FIELDS") == "1" {
		if err := os.WriteFile(requiredFieldsFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(requiredFieldsFile)
	if err != nil {
		t.Fatalf("read %s: %v", requiredFieldsFile, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date with the keys a Restore requires; regenerate with BALANCES_UPDATE_BACKUP_FIELDS=1 go test ./internal/backup -run TestBackupRequiredFields, then add the en and id labels (BACKUP_SECTION / BACKUP_FIELD in errors.json)", requiredFieldsFile)
	}
}
