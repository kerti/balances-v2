package dbtime

import (
	"database/sql/driver"
	"encoding/json"
	"testing"
	"time"
)

func jakarta(t *testing.T) *time.Location {
	t.Helper()
	return time.FixedZone("WIB", 7*3600)
}

// An instant read from the database or a file comes back in UTC whatever
// offset it carried, and it is the same moment. Offsets sort wrong as text
// (`+07:00` against `Z`), so one form is the contract (ADR-0060 R3).
//
// covers: INV-INTEGRITY-05
func TestInstant_ScanNormalisesEveryOffsetToUTC(t *testing.T) {
	want := time.Date(2026, time.March, 31, 17, 30, 15, 0, time.UTC)

	cases := []struct {
		name string
		src  any
	}{
		{"time.Time in UTC", want},
		{"time.Time at +07:00", want.In(jakarta(t))},
		{"RFC 3339 with Z", "2026-03-31T17:30:15Z"},
		{"RFC 3339 with +07:00", "2026-04-01T00:30:15+07:00"},
		{"RFC 3339 with -05:00", "2026-03-31T12:30:15-05:00"},
		{"bytes", []byte("2026-04-01T00:30:15+07:00")},
		{"Postgres text form", "2026-03-31 17:30:15+00"},
		{"Postgres text form at +07", "2026-04-01 00:30:15+07"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got Instant
			if err := got.Scan(tc.src); err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if !got.Valid {
				t.Fatal("Valid = false")
			}
			if !got.Time.Equal(want) {
				t.Errorf("instant = %s, want %s", got.Time, want)
			}
			if got.Time.Location() != time.UTC {
				t.Errorf("location = %s, want UTC", got.Time.Location())
			}
		})
	}
}

// Precision is kept as read: on Postgres Instant normalises the form but does
// not truncate (ADR-0060 R3, ruled 2026-12-24), so the M10 alphas' Backups lose
// nothing. A file's microseconds, a driver's nanoseconds and a bare second all
// parse.
//
// covers: INV-INTEGRITY-05
func TestInstant_ScanKeepsFullPrecision(t *testing.T) {
	cases := []struct {
		src  string
		nano int
	}{
		{"2026-03-31T17:30:15Z", 0},
		{"2026-03-31T17:30:15.123Z", 123_000_000},
		{"2026-03-31T17:30:15.123456Z", 123_456_000},
		{"2026-03-31T17:30:15.123456+07:00", 123_456_000},
		{"2026-03-31T17:30:15.123456789Z", 123_456_789},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			var got Instant
			if err := got.Scan(tc.src); err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if got.Time.Nanosecond() != tc.nano {
				t.Errorf("nanoseconds = %d, want %d", got.Time.Nanosecond(), tc.nano)
			}
		})
	}
}

func TestInstant_ScanNullAndRefusals(t *testing.T) {
	got := Instant{Time: time.Now(), Valid: true}
	if err := got.Scan(nil); err != nil {
		t.Fatalf("Scan(nil): %v", err)
	}
	if got.Valid {
		t.Error("Scan(nil) left Valid = true")
	}

	for _, bad := range []any{"", "not a time", "2026-02-30T00:00:00Z", "2026-03-31", 42, 1.5, true} {
		var i Instant
		if err := i.Scan(bad); err == nil {
			t.Errorf("Scan(%#v) accepted", bad)
		}
	}
}

// Value hands the driver the instant as UTC text, fixed-width, truncated to the
// millisecond (never rounded up), and nil for NULL (#1076).
//
// covers: INV-INTEGRITY-05
func TestInstant_Value(t *testing.T) {
	cases := []struct {
		name string
		at   time.Time
		want string
	}{
		{"microseconds are cut, not rounded", time.Date(2026, time.March, 31, 17, 30, 15, 123_999_999, time.UTC), "2026-03-31T17:30:15.123Z"},
		{"the offset is normalised to UTC", time.Date(2026, time.April, 1, 0, 30, 15, 0, jakarta(t)), "2026-03-31T17:30:15.000Z"},
		{"a whole second still carries .000", time.Date(2026, time.March, 31, 17, 30, 15, 0, time.UTC), "2026-03-31T17:30:15.000Z"},
		{"the last millisecond of a month", time.Date(2026, time.April, 30, 23, 59, 59, 999_999_999, time.UTC), "2026-04-30T23:59:59.999Z"},
		{"a leap day", time.Date(2028, time.February, 29, 0, 0, 0, 0, time.UTC), "2028-02-29T00:00:00.000Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := NewInstant(tc.at).Value()
			if err != nil {
				t.Fatalf("Value: %v", err)
			}
			if v != tc.want {
				t.Errorf("Value = %#v, want %q", v, tc.want)
			}
		})
	}

	if v, err := (Instant{}).Value(); err != nil || v != nil {
		t.Errorf("NULL Value = (%v, %v), want (nil, nil)", v, err)
	}
	var _ driver.Valuer = Instant{}
}

// The wire form is byte-identical to what pgtype.Timestamptz wrote: the
// instant as RFC 3339 with nanoseconds trimmed of trailing zeros, `Z` for UTC
// (the golden Backup fixtures, INV-BACKUP-11, depend on it), `null` for NULL.
//
// covers: INV-INTEGRITY-05
func TestInstant_JSONForm(t *testing.T) {
	cases := []struct {
		name string
		in   Instant
		want string
	}{
		{"whole second", NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 0, time.UTC)), `"2026-03-31T17:30:15Z"`},
		{"milliseconds", NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 120_000_000, time.UTC)), `"2026-03-31T17:30:15.12Z"`},
		{"microseconds", NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_000, time.UTC)), `"2026-03-31T17:30:15.123456Z"`},
		{"offset input writes UTC", NewInstant(time.Date(2026, 4, 1, 0, 30, 15, 0, jakarta(t))), `"2026-03-31T17:30:15Z"`},
		{"NULL", Instant{}, `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.in)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(b) != tc.want {
				t.Errorf("JSON = %s, want %s", b, tc.want)
			}
		})
	}
}

func TestInstant_JSONRoundTrip(t *testing.T) {
	type row struct {
		Created Instant `json:"created"`
		Deleted Instant `json:"deleted"`
	}
	in := row{Created: NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_000, time.UTC))}

	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var out row
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if out != in {
		t.Errorf("round trip = %+v, want %+v", out, in)
	}
	if out.Deleted.Valid {
		t.Error("a null round-tripped as a value")
	}

	// An old file's offset and microseconds are accepted and normalised.
	var old row
	if err := json.Unmarshal([]byte(`{"created":"2026-04-01T00:30:15.123456+07:00","deleted":null}`), &old); err != nil {
		t.Fatalf("Unmarshal old form: %v", err)
	}
	if old != in {
		t.Errorf("old form = %+v, want %+v", old, in)
	}

	for _, bad := range []string{`{"created":"nope"}`, `{"created":12}`, `{"created":"2026-03-31"}`} {
		if err := json.Unmarshal([]byte(bad), &row{}); err == nil {
			t.Errorf("Unmarshal(%s) accepted", bad)
		}
	}
}

// Value and Scan round trip an instant at the millisecond, at any offset it
// arrived in: what comes back is exactly the truncated instant.
func TestInstant_ValueScanRoundTrip(t *testing.T) {
	in := NewInstant(time.Date(2026, 12, 31, 23, 59, 59, 999_999_000, jakarta(t)))
	v, err := in.Value()
	if err != nil {
		t.Fatalf("Value: %v", err)
	}
	var out Instant
	if err := out.Scan(v); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if out != in.Truncated() {
		t.Errorf("round trip = %+v, want %+v", out, in.Truncated())
	}
	if again, _ := out.Value(); again != v {
		t.Errorf("a second write is %v, want the same text %v (equal instants stay equal)", again, v)
	}
}

// Truncation is the write rule (#1076): Value applies it, and this is the helper
// it calls.
//
// covers: INV-INTEGRITY-05
func TestInstant_Truncated(t *testing.T) {
	in := NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 123_456_789, time.UTC))

	got := in.Truncated()
	if got.Time.Nanosecond() != 123_000_000 {
		t.Errorf("nanoseconds = %d, want 123000000", got.Time.Nanosecond())
	}
	if !got.Valid {
		t.Error("Truncated lost Valid")
	}
	if got.Truncated() != got {
		t.Error("Truncated is not idempotent")
	}
	if (Instant{}).Truncated().Valid {
		t.Error("Truncated made a NULL valid")
	}

	// Never rounds up, even at .9995.
	if n := NewInstant(time.Date(2026, 3, 31, 17, 30, 15, 999_999_999, time.UTC)).Truncated().Time.Nanosecond(); n != 999_000_000 {
		t.Errorf("rounded: nanoseconds = %d, want 999000000", n)
	}
	// A millisecond before the epoch truncates toward the earlier millisecond.
	if n := NewInstant(time.Date(1969, 12, 31, 23, 59, 59, 999_500_000, time.UTC)).Truncated().Time.Nanosecond(); n != 999_000_000 {
		t.Errorf("pre-epoch: nanoseconds = %d, want 999000000", n)
	}
}

// Equal instants stay equal under truncation, at any offset: a displaced
// Snapshot's deleted_at and its replacement's created_at are one instant, and
// they still are after both are truncated (ADR-0060 R2, `archivedWith`).
//
// covers: INV-INTEGRITY-05
func TestInstant_EqualInstantsStayEqualUnderTruncation(t *testing.T) {
	base := time.Date(2026, 3, 31, 17, 30, 15, 123_456_789, time.UTC)

	a := NewInstant(base)
	b := NewInstant(base.In(jakarta(t)))
	if a != b {
		t.Fatalf("the same instant in two zones is not equal after NewInstant: %+v vs %+v", a, b)
	}
	if a.Truncated() != b.Truncated() {
		t.Errorf("equal instants diverged under truncation: %+v vs %+v", a.Truncated(), b.Truncated())
	}

	// Read back from a driver, at microseconds, then truncated: still one instant.
	var fromDB Instant
	if err := fromDB.Scan(base.Truncate(time.Microsecond).In(jakarta(t))); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if fromDB.Truncated() != a.Truncated() {
		t.Errorf("microsecond read %+v and nanosecond write %+v truncate apart", fromDB.Truncated(), a.Truncated())
	}

	// The one case that collapses is two instants inside a single millisecond,
	// which R3 accepts: no person soft-deletes twice in a millisecond.
	c := NewInstant(base.Add(400 * time.Microsecond))
	if c == a {
		t.Error("distinct instants compared equal before truncation")
	}
	if c.Truncated() != a.Truncated() {
		t.Errorf("instants inside one millisecond should collapse: %+v vs %+v", c.Truncated(), a.Truncated())
	}
}
