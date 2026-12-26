package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/httperr"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/scaled"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// setDecimal writes d into the decimal field `column` (by JSON name) of the first
// row of the section `section` of h, through reflection, so one loop can poison
// every column the range table names.
func setDecimal(t *testing.T, h *HouseholdData, section, column string, d decimal.Decimal) {
	t.Helper()
	root := reflect.ValueOf(h).Elem()
	var row reflect.Value
	for i := 0; i < root.NumField(); i++ {
		if jsonName(root.Type().Field(i)) != section {
			continue
		}
		f := root.Field(i)
		if f.Kind() == reflect.Slice {
			if f.Len() == 0 {
				t.Fatalf("section %s has no row to poison", section)
			}
			row = f.Index(0)
		} else {
			row = f
		}
	}
	if !row.IsValid() {
		t.Fatalf("no section %s", section)
	}
	for i := 0; i < row.NumField(); i++ {
		if jsonName(row.Type().Field(i)) != column {
			continue
		}
		f := row.Field(i)
		// The field is a decimal.Decimal or one of the scaled wrappers, possibly
		// behind a pointer; build a value of whichever it holds.
		elem := f.Type()
		if f.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		v := reflect.New(elem).Elem()
		switch elem {
		case num4Type:
			v.Set(reflect.ValueOf(scaled.Num4{Decimal: d}))
		case num8Type:
			v.Set(reflect.ValueOf(scaled.Num8{Decimal: d}))
		default:
			v.Set(reflect.ValueOf(d))
		}
		if f.Kind() == reflect.Pointer {
			p := reflect.New(elem)
			p.Elem().Set(v)
			f.Set(p)
		} else {
			f.Set(v)
		}
		return
	}
	t.Fatalf("no field %s in section %s", column, section)
}

// withEveryDecimalSection is fullValidEnv plus the sections it leaves empty, with
// the one column whose zero is out of range (gold purity, 0 < x <= 1) set to a
// real value, so every column is in range until a test moves it.
func withEveryDecimalSection() *Envelope {
	env := fullValidEnv()
	env.Household.InflationRates = []db.InflationRate{{}}
	env.Household.Golds[0].Purity = scaled.N4(decimal.RequireFromString("0.9999"))
	return env
}

// A Backup decimal outside its column's range, or with more decimals than the
// column holds, is refused with an error naming the section and the field, for
// every one of the 25 decimal columns a Backup carries (the 42 monthly_reports
// figures are rematerialised, never carried). Nothing is truncated or rounded
// to make it fit. The boundary itself loads.
//
// covers: INV-BACKUP-17
func TestValidateDecimals_everyBackupColumn(t *testing.T) {
	section := map[string]string{}
	for s, table := range sectionTables {
		section[table] = s
	}

	checked := 0
	for _, col := range scaled.Columns {
		if col.Table == "monthly_reports" {
			continue
		}
		sec, ok := section[col.Table]
		if !ok {
			t.Errorf("%s.%s: its table has no Backup section in sectionTables", col.Table, col.Column)
			continue
		}
		checked++
		t.Run(sec+"."+col.Column, func(t *testing.T) {
			maxStored := decimal.New(col.Kind.Max, -col.Kind.Scale)
			over := maxStored.Add(decimal.New(1, -col.Kind.Scale)) // one unit past the range
			tooPrecise := decimal.New(1, -(col.Kind.Scale + 1))    // a digit past the scale

			ok := withEveryDecimalSection()
			setDecimal(t, &ok.Household, sec, col.Column, maxStored)
			if err := validateDecimals(ok); err != nil {
				t.Fatalf("the boundary %s must load, got %v", maxStored, err)
			}

			for _, bad := range []struct {
				name string
				v    decimal.Decimal
			}{{"one past the range", over}, {"a digit past the scale", tooPrecise}} {
				env := withEveryDecimalSection()
				setDecimal(t, &env.Household, sec, col.Column, bad.v)
				err := validateDecimals(env)
				if !errors.Is(err, ErrValidationFailed) {
					t.Fatalf("%s: want ErrValidationFailed, got %v", bad.name, err)
				}
				if !strings.Contains(err.Error(), sec) || !strings.Contains(err.Error(), col.Column) {
					t.Errorf("%s: the error must name the section %q and field %q, got %q", bad.name, sec, col.Column, err.Error())
				}
			}
			if col.Kind.Min < 0 {
				env := withEveryDecimalSection()
				setDecimal(t, &env.Household, sec, col.Column, over.Neg())
				if err := validateDecimals(env); !errors.Is(err, ErrValidationFailed) {
					t.Errorf("negative one past the range: want ErrValidationFailed, got %v", err)
				}
			}
		})
	}
	if checked != 25 {
		t.Errorf("checked %d columns, want the 25 a Backup carries", checked)
	}
}

// Validate runs the decimal check, so a preview and a commit both refuse a file a
// column cannot hold before anything else happens; an envelope of in-range
// decimals passes. The message names the place, never the figure.
//
// covers: INV-BACKUP-17
func TestValidate_refusesAnOutOfRangeDecimal(t *testing.T) {
	env := withEveryDecimalSection()
	if err := validateDecimals(env); err != nil {
		t.Fatalf("an envelope of in-range decimals must pass, got %v", err)
	}
	// A 16-digit amount: valid in the numeric(20,4) column today, refused now.
	setDecimal(t, &env.Household, "asset_snapshots", "amount", decimal.RequireFromString("1234567890123456.5"))
	_, err := Validate(env, Caller{})
	if !errors.Is(err, ErrValidationFailed) || !strings.Contains(err.Error(), "asset_snapshots") {
		t.Fatalf("Validate: want ErrValidationFailed naming asset_snapshots, got %v", err)
	}
	if strings.Contains(err.Error(), "1234567890123456") {
		t.Errorf("the message must not carry the figure: %q", err.Error())
	}
}

// A refused Restore changes nothing: the file is refused before the wipe, so the
// caller's Household is exactly as it was (raw COUNT(*), not a soft-delete-aware
// getter), on both the preview and the commit.
//
// covers: INV-BACKUP-17
func TestRestoreEndpoints_refusesAnOutOfRangeDecimalBeforeAnyWipe(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := testutil.CreateHouseholdWithUser(t, q, "Alice")
	aliceCtx := identity.WithUser(context.Background(), alice)
	seedHousehold(aliceCtx, t, tdb.Pool, alice)
	h := New(tdb.Pool, "http://test.local", &stubIssuer{}, &stubNotifier{}, false, DemoConfig{})

	count := func(query string) int {
		t.Helper()
		var n int
		if err := tdb.Pool.QueryRowContext(context.Background(), query).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	const snapshots = `SELECT COUNT(*) FROM asset_snapshots`
	const assets = `SELECT COUNT(*) FROM assets`
	beforeSnapshots, beforeAssets := count(snapshots), count(assets)
	if beforeSnapshots == 0 || beforeAssets == 0 {
		t.Fatalf("the seeded household must have rows to lose, got %d snapshots %d assets", beforeSnapshots, beforeAssets)
	}

	// Tamper with a real export: one amount a digit too wide for its column.
	var env map[string]any
	if err := json.Unmarshal(gunzip(t, exportBytes(aliceCtx, t, h)), &env); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	rows := env["household"].(map[string]any)["asset_snapshots"].([]any)
	rows[0].(map[string]any)["amount"] = "1234567890123.5"
	tampered, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("encode: %v", err)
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
			// The wire names the place, never the figure (ADR-0060 R1, ADR-0027).
			var env httperr.Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			wantArgs := map[string]any{"section": "asset_snapshots", "row": float64(1), "field": "amount", "reason": "range"}
			if env.Code != httperr.CodeBackupValueOutOfRange || !reflect.DeepEqual(env.Args, wantArgs) {
				t.Errorf("envelope = %+v, want %s with args %v", env, httperr.CodeBackupValueOutOfRange, wantArgs)
			}
			if bytes.Contains(rec.Body.Bytes(), []byte("1234567890123")) {
				t.Errorf("the figure leaked onto the wire: %s", rec.Body.String())
			}
			if got := count(snapshots); got != beforeSnapshots {
				t.Errorf("asset_snapshots: want %d (untouched), got %d", beforeSnapshots, got)
			}
			if got := count(assets); got != beforeAssets {
				t.Errorf("assets: want %d (untouched), got %d", beforeAssets, got)
			}
		})
	}

	// The same file with the amount back inside its range restores, so the refusal
	// above was the range and nothing else.
	rows[0].(map[string]any)["amount"] = "999999999999.9999"
	good, _ := json.Marshal(env)
	rec := postBackup(aliceCtx, t, h.handleRestoreCommit, "/api/backup/restore/commit", gzipBytes(t, good))
	if rec.Code != http.StatusOK {
		t.Fatalf("a boundary amount must restore: status %d, body=%s", rec.Code, rec.Body.String())
	}
}

// The refusal's wire shape for each rule: BACKUP_VALUE_OUT_OF_RANGE, 422, args
// section / row (1-based) / field / reason, wrapped or bare; a plain
// ErrValidationFailed stays the generic code.
//
// covers: INV-BACKUP-17
func TestWriteRestoreErr_decimalRefusalShape(t *testing.T) {
	env := withEveryDecimalSection()
	setDecimal(t, &env.Household, "golds", "purity", decimal.RequireFromString("0.99999"))
	err := validateDecimals(env)
	rec := httptest.NewRecorder()
	writeRestoreErr(rec, fmt.Errorf("restore: %w", err))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	var got httperr.Envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	want := map[string]any{"section": "golds", "row": float64(1), "field": "purity", "reason": "scale"}
	if got.Code != httperr.CodeBackupValueOutOfRange || !reflect.DeepEqual(got.Args, want) {
		t.Errorf("envelope = %+v, want %s %v", got, httperr.CodeBackupValueOutOfRange, want)
	}
}

// fieldsFile is the list of (section, field) pairs a refused Restore can name,
// shared with the frontend, whose vitest checks every pair has a readable label in
// both locales. It is derived from the same two tables the check walks
// (sectionTables and scaled.Columns), so a decimal column added later fails here
// until the file, and then the frontend labels, follow.
const fieldsFile = "../../../frontend/src/lib/backupDecimalFields.json"

type sectionField struct {
	Section string `json:"section"`
	Field   string `json:"field"`
}

func emittableFields() []sectionField {
	section := map[string]string{}
	for s, table := range sectionTables {
		section[table] = s
	}
	var out []sectionField
	for _, col := range scaled.Columns {
		if s, ok := section[col.Table]; ok {
			out = append(out, sectionField{s, col.Column})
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

// covers: INV-BACKUP-17
func TestBackupDecimalFields_matchTheFrontendList(t *testing.T) {
	want, err := json.MarshalIndent(emittableFields(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv("BALANCES_UPDATE_BACKUP_FIELDS") == "1" {
		if err := os.WriteFile(fieldsFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(fieldsFile)
	if err != nil {
		t.Fatalf("read %s: %v", fieldsFile, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date with the sections and decimal columns a Restore can refuse; regenerate with BALANCES_UPDATE_BACKUP_FIELDS=1 go test ./internal/backup -run TestBackupDecimalFields, then add the en and id labels (BACKUP_SECTION / BACKUP_FIELD in errors.json)", fieldsFile)
	}
}
