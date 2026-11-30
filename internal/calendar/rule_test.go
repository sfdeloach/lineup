package calendar_test

import (
	"reflect"
	"testing"

	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/lineup"
)

var defaults = calendar.Defaults{Morning: []string{"09:30", "11:00"}, Evening: "18:00", Maundy: "19:00"}

// CAL-2: Easter matches the published dates for 2027–2036, and Maundy
// Thursday is three days before it.
func TestEaster(t *testing.T) {
	published := map[int]string{
		2027: "2027-03-28", 2028: "2028-04-16", 2029: "2029-04-01", 2030: "2030-04-21",
		2031: "2031-04-13", 2032: "2032-03-28", 2033: "2033-04-17", 2034: "2034-04-09",
		2035: "2035-03-25", 2036: "2036-04-13",
	}
	for y, want := range published {
		if got := calendar.Easter(y).Format(lineup.DateLayout); got != want {
			t.Errorf("Easter %d = %s, want %s", y, got, want)
		}
	}
	if got := calendar.MaundyThursday(2027).Format(lineup.DateLayout); got != "2027-03-25" {
		t.Errorf("Maundy Thursday 2027 = %s, want 2027-03-25", got)
	}
}

type row struct{ key, date, format string }

func rows(os []calendar.Occasion) []row {
	var rs []row
	for _, o := range os {
		rs = append(rs, row{o.Key, o.Date, o.Format})
	}
	return rs
}

// CAL-1: the 2027 default services match a hand-built list.
func TestRule2027(t *testing.T) {
	want := []row{
		{"2027-01-morning", "2027-01-03", "morning"}, {"2027-01-evening", "2027-01-17", "evening"},
		{"2027-02-morning", "2027-02-07", "morning"}, {"2027-02-evening", "2027-02-21", "evening"},
		{"2027-03-morning", "2027-03-07", "morning"}, {"2027-03-evening", "2027-03-21", "evening"},
		{"2027-maundy", "2027-03-25", "morning"},
		{"2027-04-morning", "2027-04-04", "morning"}, {"2027-04-evening", "2027-04-18", "evening"},
		{"2027-05-morning", "2027-05-02", "morning"}, {"2027-05-evening", "2027-05-16", "evening"},
		{"2027-06-morning", "2027-06-06", "morning"}, {"2027-06-evening", "2027-06-20", "evening"},
		{"2027-07-morning", "2027-07-04", "morning"}, {"2027-07-evening", "2027-07-18", "evening"},
		{"2027-08-morning", "2027-08-01", "morning"}, {"2027-08-evening", "2027-08-15", "evening"},
		{"2027-09-morning", "2027-09-05", "morning"}, {"2027-09-evening", "2027-09-19", "evening"},
		{"2027-10-morning", "2027-10-03", "morning"}, {"2027-10-evening", "2027-10-17", "evening"},
		{"2027-11-morning", "2027-11-07", "morning"}, {"2027-11-evening", "2027-11-21", "evening"},
		{"2027-12-morning", "2027-12-05", "morning"}, {"2027-12-evening", "2027-12-19", "evening"},
	}
	os := calendar.Rule(2027, "", defaults)
	if got := rows(os); !reflect.DeepEqual(got, want) {
		t.Fatalf("2027 rule:\n got %v\nwant %v", got, want)
	}
	for _, o := range os {
		wantN := 1
		if o.Kind == calendar.KindMorning {
			wantN = 2
		}
		if o.Services() != wantN || o.Source != calendar.ByRule || o.RuleDate != o.Date {
			t.Errorf("%s: %d services, source %s, rule date %s", o.Key, o.Services(), o.Source, o.RuleDate)
		}
		if _, ok := calendar.KeyYear(o.Key); !ok {
			t.Errorf("%s: KeyYear refused its own key", o.Key)
		}
	}
	if !reflect.DeepEqual(os[0].Times, defaults.Morning) || os[1].Times[0] != "18:00" || os[6].Times[0] != "19:00" {
		t.Errorf("times not taken from the defaults: %v %v %v", os[0].Times, os[1].Times, os[6].Times)
	}
}

// CAL-4: Ligonier Sunday on a 1st Sunday moves that morning to the 2nd
// Sunday; the evening stays on the 3rd. On any other Sunday it changes
// nothing.
func TestRuleLigonier(t *testing.T) {
	os := calendar.Rule(2027, "2027-03-07", defaults)
	got := map[string]string{}
	for _, o := range os {
		got[o.Key] = o.Date
	}
	if got["2027-03-morning"] != "2027-03-14" || got["2027-03-evening"] != "2027-03-21" {
		t.Errorf("March with Ligonier on the 1st: morning %s, evening %s", got["2027-03-morning"], got["2027-03-evening"])
	}
	if got["2027-04-morning"] != "2027-04-04" {
		t.Errorf("April moved: %s", got["2027-04-morning"])
	}
	if !reflect.DeepEqual(rows(calendar.Rule(2027, "2027-03-14", defaults)), rows(calendar.Rule(2027, "", defaults))) {
		t.Error("Ligonier on a 2nd Sunday changed the rule")
	}
}

func TestKeys(t *testing.T) {
	for key, ok := range map[string]bool{
		"2027-01-morning": true, "2027-12-evening": true, "2027-maundy": true,
		"2027-13-morning": false, "2027-01-noon": false, "added-3": false, "x": false, "2027-1-morning": false,
	} {
		if _, got := calendar.KeyYear(key); got != ok {
			t.Errorf("KeyYear(%q) = %v", key, got)
		}
	}
	if id, ok := calendar.AddedID(calendar.AddedKey(7)); !ok || id != 7 {
		t.Errorf("AddedID round trip: %d %v", id, ok)
	}
}
