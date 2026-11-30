package calendar_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
)

var now = time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

func byKey(t *testing.T, os []calendar.Occasion) map[string]calendar.Occasion {
	t.Helper()
	m := map[string]calendar.Occasion{}
	for _, o := range os {
		m[o.Key] = o
	}
	return m
}

func effective(t *testing.T, q calendar.Querier, from, to string) map[string]calendar.Occasion {
	t.Helper()
	os, err := calendar.Effective(context.Background(), q, defaults, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return byKey(t, os)
}

// CAL-3, CAL-4, CAL-9: a change is stored apart from the rule and keyed
// by the occasion, so it survives a Ligonier Sunday entered later and
// working the year out again. Each occasion says where its date came from.
func TestEffectiveChangesSurvive(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)

	// Move March's morning to the 14th at one service, cancel May's
	// evening, and add a service.
	if _, err := calendar.Save(ctx, d, calendar.Change{Occurrence: "2027-03-morning", Date: "2027-03-14",
		Format: "morning", Times: []string{"10:00"}}, "test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := calendar.Save(ctx, d, calendar.Change{Occurrence: "2027-05-evening", Cancelled: true}, "test", now); err != nil {
		t.Fatal(err)
	}
	id, err := calendar.Save(ctx, d, calendar.Change{Date: "2027-12-24", Format: "evening", Times: []string{"19:00"}}, "test", now)
	if err != nil {
		t.Fatal(err)
	}
	// Ligonier Sunday on March's 1st Sunday would move the rule date to
	// the 14th as well; the stored change still wins.
	if _, err := calendar.SetLigonier(ctx, d, 2027, "2027-03-07", "test", now); err != nil {
		t.Fatal(err)
	}

	for range 2 { // and again: nothing is generated, so re-reading gives the same
		m := effective(t, d, "2027-01-01", "2027-12-31")
		if len(m) != 26 {
			t.Errorf("%d occasions, want 25 by the rule plus 1 added", len(m))
		}
		mar := m["2027-03-morning"]
		if mar.Source != calendar.Changed || mar.Date != "2027-03-14" || mar.Services() != 1 || mar.Times[0] != "10:00" {
			t.Errorf("March morning: %+v", mar)
		}
		if mar.RuleDate != "2027-03-14" {
			t.Errorf("March rule date with Ligonier = %s, want 2027-03-14", mar.RuleDate)
		}
		if may := m["2027-05-evening"]; may.Source != calendar.Cancelled || may.Date != "2027-05-16" || may.Generated() {
			t.Errorf("May evening: %+v", may)
		}
		if x := m[calendar.AddedKey(id)]; x.Source != calendar.Added || x.Date != "2027-12-24" || x.Format != "evening" {
			t.Errorf("added: %+v", x)
		}
		if jan := m["2027-01-morning"]; jan.Source != calendar.ByRule || !jan.Generated() {
			t.Errorf("January morning: %+v", jan)
		}
		// CAL-1: evening occasions are generated too (EVE-1).
		if ev := m["2027-01-evening"]; !ev.Generated() {
			t.Error("evening occasion not generated")
		}
	}

	// Back to the rule, and the addition removed.
	if err := calendar.Reset(ctx, d, "2027-03-morning"); err != nil {
		t.Fatal(err)
	}
	if err := calendar.Remove(ctx, d, id); err != nil {
		t.Fatal(err)
	}
	m := effective(t, d, "2027-01-01", "2027-12-31")
	if mar := m["2027-03-morning"]; mar.Source != calendar.ByRule || mar.Date != "2027-03-14" || mar.Services() != 2 {
		t.Errorf("March after reset: %+v", mar)
	}
	if len(m) != 25 {
		t.Errorf("%d occasions after removing the addition", len(m))
	}
	if err := calendar.Remove(ctx, d, id); !errors.Is(err, calendar.ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
}

// A move across a year end is still found, under its own key.
func TestEffectiveAcrossYears(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	if _, err := calendar.Save(ctx, d, calendar.Change{Occurrence: "2027-12-evening", Date: "2028-01-02",
		Format: "evening", Times: []string{"18:00"}}, "test", now); err != nil {
		t.Fatal(err)
	}
	m := effective(t, d, "2028-01-01", "2028-01-31")
	if o, ok := m["2027-12-evening"]; !ok || o.Date != "2028-01-02" {
		t.Errorf("moved December evening not found in January: %+v", m)
	}
	o, err := calendar.Find(ctx, d, defaults, "2027-12-evening")
	if err != nil || o.Date != "2028-01-02" {
		t.Errorf("Find: %+v %v", o, err)
	}
	if _, err := calendar.Find(ctx, d, defaults, "added-99"); !errors.Is(err, calendar.ErrNotFound) {
		t.Errorf("Find unknown: %v", err)
	}
}

// CAL-3: what a change may be.
func TestCheck(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	cases := []struct {
		name, key string
		c         calendar.Change
		field     string // "" means accepted
	}{
		{"move", "2027-01-morning", calendar.Change{Date: "2027-01-10", Format: "morning", Times: []string{"09:30", "11:00"}}, ""},
		{"one service", "2027-01-morning", calendar.Change{Date: "2027-01-03", Format: "morning", Times: []string{"10:00"}}, ""},
		{"cancel", "2027-01-morning", calendar.Change{Cancelled: true}, ""},
		{"no date", "2027-01-morning", calendar.Change{Format: "morning", Times: []string{"09:30"}}, "date"},
		{"bad date", "2027-01-morning", calendar.Change{Date: "Jan 10", Format: "morning", Times: []string{"09:30"}}, "date"},
		{"past", "2027-01-morning", calendar.Change{Date: "2026-11-01", Format: "morning", Times: []string{"09:30"}}, "date"},
		{"format", "2027-01-morning", calendar.Change{Date: "2027-01-10", Format: "noon", Times: []string{"09:30"}}, "format"},
		{"time", "2027-01-morning", calendar.Change{Date: "2027-01-10", Format: "morning", Times: []string{"9:30"}}, "time1"},
		{"order", "2027-01-morning", calendar.Change{Date: "2027-01-10", Format: "morning", Times: []string{"11:00", "09:30"}}, "time2"},
		{"evening two", "2027-01-evening", calendar.Change{Date: "2027-01-17", Format: "evening", Times: []string{"18:00", "19:00"}}, "time2"},
		// February's morning is on the 7th: moving January's there clashes.
		{"clash", "2027-01-morning", calendar.Change{Date: "2027-02-07", Format: "morning", Times: []string{"09:30"}}, "date"},
		// An evening on a morning date is fine.
		{"other format", "", calendar.Change{Date: "2027-02-07", Format: "evening", Times: []string{"18:00"}}, ""},
	}
	for _, tc := range cases {
		p, err := calendar.Check(ctx, d, defaults, tc.key, tc.c, "2026-12-01")
		if err != nil {
			t.Fatal(err)
		}
		_, got := p[tc.field]
		switch {
		case tc.field == "" && len(p) > 0:
			t.Errorf("%s: refused: %v", tc.name, p)
		case tc.field != "" && !got:
			t.Errorf("%s: want a problem with %s, got %v", tc.name, tc.field, p)
		}
	}
}

// CAL-4: Ligonier Sunday must be a Sunday in its year.
func TestLigonier(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	for _, tc := range []struct {
		date string
		ok   bool
	}{{"2027-03-07", true}, {"2027-03-08", false}, {"2028-03-05", false}, {"x", false}, {"", true}} {
		date, ok := tc.date, tc.ok
		_, err := calendar.SetLigonier(ctx, d, 2027, date, "test", now)
		var ce *check.Error
		if ok != (err == nil) || (!ok && !errors.As(err, &ce)) {
			t.Errorf("SetLigonier(%q): %v", date, err)
		}
	}
	if got, _ := calendar.Ligonier(ctx, d, 2027); got != "" {
		t.Errorf("cleared Ligonier = %q", got)
	}
}

func TestSameAsRule(t *testing.T) {
	o := calendar.Rule(2027, "", defaults)[0]
	if !calendar.SameAsRule(defaults, o, calendar.Change{Date: o.Date, Format: "morning", Times: []string{"09:30", "11:00"}}) {
		t.Error("an unchanged occasion isn't the same as the rule")
	}
	if calendar.SameAsRule(defaults, o, calendar.Change{Date: o.Date, Format: "morning", Times: []string{"09:30"}}) {
		t.Error("one service is the same as the rule")
	}
}
