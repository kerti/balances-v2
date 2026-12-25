package backup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

// A Backup row that omits a key its column cannot do without is refused before
// any wipe (ADR-0036 amendment, ADR-0060 R7).
//
// Decoding the envelope into the generated row structs cannot see an omission:
// a missing key and a present zero both leave the Go zero value, so a snapshot
// with no "amount" would restore as 0. the old json_populate_recordset load used to
// insert NULL for a missing key and let the NOT NULL column refuse it; the typed
// load needs that refusal back, and SQLite's STRICT tables would not give it
// (a zero is a valid INTEGER). So the keys each row actually carries are read
// off the raw JSON alongside the decode (presence, never the value: a present
// 0 or "" is fine), and every required key must be among them.

// rowKeys is the keys one JSON object carries. A key whose value is null counts
// as absent: it would have been NULL.
type rowKeys map[string]struct{}

func (k *rowKeys) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*k = make(rowKeys, len(m))
	for key, v := range m {
		if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			(*k)[key] = struct{}{}
		}
	}
	return nil
}

// sectionKeys is the keys of each row of a section: a JSON array of objects, or
// the one object of the household section.
type sectionKeys []rowKeys

func (s *sectionKeys) UnmarshalJSON(b []byte) error {
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		return json.Unmarshal(b, (*[]rowKeys)(s))
	}
	var k rowKeys
	if err := json.Unmarshal(b, &k); err != nil {
		return err
	}
	*s = sectionKeys{k}
	return nil
}

// readPresence is the keys every row of every section carries, from the raw file.
func readPresence(raw []byte) (map[string]sectionKeys, error) {
	var doc struct {
		Household map[string]sectionKeys `json:"household"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Household, nil
}

// nullableInstants are the Instant columns that may be NULL: an Instant is one
// Go type for a nullable column and a NOT NULL one, so the struct cannot say.
// TestRequiredKeys_matchTheSchema fails on a column that disagrees.
var nullableInstants = map[string]bool{"deleted_at": true}

// absentBefore names the keys a file written before a format version legitimately
// lacks, because the column arrived with that version and a transform backfills
// it (see `transforms`). Such a key may be missing from a file whose own
// format_version is below `version`; it is required from then on.
var absentBefore = []struct {
	section, field string
	version        int
}{
	{"bonds", "coupon_disposition", 2},           // transforms[1]
	{"household", "assumed_annual_inflation", 3}, // transforms[2]
	{"assets", "entry_type", 4},                  // transforms[3]
	{"liabilities", "entry_type", 4},             // transforms[3]
	{"receivables", "entry_type", 4},             // transforms[3]
	{"investments", "entry_type", 4},             // transforms[3]
}

// requiredKeys is the JSON names a section's row must carry: every field that is
// not a pointer (sqlc makes a nullable column a pointer, so a non-pointer is a
// NOT NULL column), less the nullable Instants. Derived from the row struct, a
// new NOT NULL column is required the day sqlc generates its field; the schema
// test pins the derivation to the database's own NOT NULL columns.
func requiredKeys(rowType reflect.Type) []string {
	var keys []string
	for i := 0; i < rowType.NumField(); i++ {
		f := rowType.Field(i)
		name := jsonName(f)
		if name == "" || name == "-" || f.Type.Kind() == reflect.Pointer {
			continue
		}
		if f.Type == reflect.TypeOf(dbtime.Instant{}) && nullableInstants[name] {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

// MissingKeyRefusal is validateRequiredKeys' refusal of one row: where it is (the
// section, its 1-based row, the field) and never a value. It is an
// ErrValidationFailed, which the Restore handlers answer as 422
// BACKUP_FIELD_MISSING with that place as the envelope's args.
type MissingKeyRefusal struct {
	Section string
	Row     int
	Field   string
}

func (e *MissingKeyRefusal) Error() string {
	return fmt.Sprintf("%v: %s row %d: %s is missing", ErrValidationFailed, e.Section, e.Row, e.Field)
}

func (e *MissingKeyRefusal) Unwrap() error { return ErrValidationFailed }

// validateRequiredKeys refuses a parsed file with a row missing a key it
// requires. An envelope built in Go, not read from a file, carries no presence
// and is not checked: there is nothing to read an omission from.
func validateRequiredKeys(env *Envelope) error {
	if env.presence == nil {
		return nil
	}
	exempt := map[[2]string]bool{}
	for _, a := range absentBefore {
		if env.sourceFormatVersion < a.version {
			exempt[[2]string{a.section, a.field}] = true
		}
	}
	for _, s := range loadSections {
		rows, err := sectionRows(&env.Household, s.section)
		if err != nil {
			return err
		}
		required := requiredKeys(sectionRowType(s.section))
		present := env.presence[s.section]
		for r := range rows {
			var have rowKeys
			if r < len(present) {
				have = present[r]
			}
			for _, key := range required {
				if _, ok := have[key]; !ok && !exempt[[2]string{s.section, key}] {
					return &MissingKeyRefusal{Section: s.section, Row: r + 1, Field: key}
				}
			}
		}
	}
	return nil
}
