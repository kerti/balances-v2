package dbtime

import (
	"encoding/json"
	"testing"
	"time"
)

func mustDate(t *testing.T, y int, m time.Month, d int) Date {
	t.Helper()
	return NewDate(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

// A Date is a calendar day with no zone. Whatever the driver or file hands over,
// the day it names is the day written, never shifted by an offset.
//
// covers: INV-INTEGRITY-06
func TestDate_ScanKeepsTheWrittenDay(t *testing.T) {
	want := mustDate(t, 2026, time.May, 31)

	cases := []struct {
		name string
		src  any
	}{
		{"text", "2026-05-31"},
		{"bytes", []byte("2026-05-31")},
		{"midnight UTC time.Time (the pgx date)", time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)},
		{"time.Time carrying a time of day", time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)},
		{"time.Time in another zone keeps its local day", time.Date(2026, 5, 31, 1, 0, 0, 0, time.FixedZone("WIB", 7*3600))},
		{"a Backup's midnight form", "2026-05-31T00:00:00Z"},
		{"an offset form keeps its written day", "2026-05-31T00:00:00+07:00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got Date
			if err := got.Scan(tc.src); err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if got != want {
				t.Errorf("date = %+v, want %+v", got, want)
			}
		})
	}
}

func TestDate_ScanRefusals(t *testing.T) {
	for _, bad := range []any{"", "2026-02-30", "2026-5-01", "31/05/2026", "2026-05-31 10:00", "May", 20260531, 1.5, true, nil} {
		var d Date
		if err := d.Scan(bad); err == nil {
			t.Errorf("Scan(%#v) accepted as %+v", bad, d)
		}
	}
}

// The text a Date writes is YYYY-MM-DD and nothing else; a leap day and a month
// boundary survive it.
//
// covers: INV-INTEGRITY-06
func TestDate_ValueIsYYYYMMDD(t *testing.T) {
	cases := []struct {
		in   Date
		want string
	}{
		{mustDate(t, 2026, time.May, 31), "2026-05-31"},
		{mustDate(t, 2026, time.June, 1), "2026-06-01"},
		{mustDate(t, 2028, time.February, 29), "2028-02-29"},
		{mustDate(t, 2026, time.January, 1), "2026-01-01"},
		{NewDate(time.Date(2026, 5, 31, 23, 59, 59, 999, time.FixedZone("WIB", 7*3600))), "2026-05-31"},
	}
	for _, tc := range cases {
		v, err := tc.in.Value()
		if err != nil {
			t.Fatalf("Value: %v", err)
		}
		if v != tc.want {
			t.Errorf("Value = %v, want %s", v, tc.want)
		}
		var back Date
		if err := back.Scan(v); err != nil || back != tc.in {
			t.Errorf("round trip of %s = (%+v, %v)", tc.want, back, err)
		}
	}
}

// The wire form is unchanged: a date column marshalled as time.Time did, midnight
// UTC in RFC 3339 (the golden Backup fixtures, INV-BACKUP-11). Reading takes that
// form and the bare day.
//
// covers: INV-INTEGRITY-06
func TestDate_JSONForm(t *testing.T) {
	b, err := json.Marshal(mustDate(t, 2026, time.May, 31))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if want := `"2026-05-31T00:00:00Z"`; string(b) != want {
		t.Errorf("JSON = %s, want %s", b, want)
	}

	type row struct {
		Day  Date  `json:"day"`
		Next *Date `json:"next"`
	}
	var got row
	if err := json.Unmarshal([]byte(`{"day":"2026-05-31","next":"2026-06-01T00:00:00Z"}`), &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Day != mustDate(t, 2026, time.May, 31) {
		t.Errorf("day = %+v", got.Day)
	}
	if got.Next == nil || *got.Next != mustDate(t, 2026, time.June, 1) {
		t.Errorf("next = %+v", got.Next)
	}
	if err := json.Unmarshal([]byte(`{"day":"2026-02-30"}`), &row{}); err == nil {
		t.Error("an impossible date was accepted")
	}
}

// A JSON null leaves a Date as it was, as it does a time.Time, so a nullable
// date column read as a non-pointer Date does not refuse a Backup's null.
func TestDate_UnmarshalJSONNullIsANoOp(t *testing.T) {
	d := mustDate(t, 2026, time.May, 31)
	if err := json.Unmarshal([]byte("null"), &d); err != nil {
		t.Fatalf("Unmarshal(null): %v", err)
	}
	if got := d.String(); got != "2026-05-31" {
		t.Errorf("after null = %s, want 2026-05-31 unchanged", got)
	}
}
