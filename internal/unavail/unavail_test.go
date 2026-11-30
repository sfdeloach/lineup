package unavail_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/unavail"
)

var now = time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

const today = "2026-12-01"

func id(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func add(t *testing.T, d *sql.DB, e unavail.Entry) unavail.Entry {
	t.Helper()
	e, err := unavail.Add(context.Background(), d, e, "admin-ui", today, now)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSlotOf(t *testing.T) {
	cases := []struct {
		format   string
		no       int
		occasion string
		want     unavail.Slot
	}{
		{"morning", 1, "2027-01-morning", unavail.First},
		{"morning", 2, "2027-01-morning", unavail.Second},
		{"morning", 1, "2027-maundy", unavail.Evening}, // Maundy Thursday counts as evening
		{"evening", 1, "2027-01-evening", unavail.Evening},
		{"morning", 2, "added-4", unavail.Second},
		{"morning", 1, "", unavail.First}, // made by hand
		{"evening", 1, "", unavail.Evening},
	}
	for _, c := range cases {
		if got := unavail.SlotOf(c.format, c.no, c.occasion); got != c.want {
			t.Errorf("SlotOf(%s, %d, %q) = %s, want %s", c.format, c.no, c.occasion, got, c.want)
		}
	}
}

func TestCovers(t *testing.T) {
	e := unavail.Entry{From: "2027-01-03", To: "2027-01-31", First: true, Evening: true}
	for _, c := range []struct {
		date string
		slot unavail.Slot
		want bool
	}{
		{"2027-01-03", unavail.First, true},
		{"2027-01-31", unavail.Evening, true},
		{"2027-01-03", unavail.Second, false},
		{"2027-01-02", unavail.First, false},
		{"2027-02-01", unavail.First, false},
	} {
		if got := e.Covers(c.date, c.slot); got != c.want {
			t.Errorf("Covers(%s, %s) = %v", c.date, c.slot, got)
		}
	}
	if e.Services() != "1st service and evening" || e.Summary() != "2027-01-03 to 2027-01-31, 1st service and evening" {
		t.Errorf("Services %q, Summary %q", e.Services(), e.Summary())
	}
	one := unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true, Second: true, Evening: true}
	if one.Dates() != "Sun Jan 3, 2027" || one.Services() != "all services" {
		t.Errorf("Dates %q, Services %q", one.Dates(), one.Services())
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	baker := id(t, d, "Deacon Baker")
	pastor := id(t, d, "Pastor Allen")
	good := unavail.Entry{OfficerID: baker, From: "2026-12-06", To: "2027-01-03", First: true}
	cases := map[string]struct {
		edit  func(*unavail.Entry)
		field string
	}{
		"no officer":   {func(e *unavail.Entry) { e.OfficerID = 0 }, "officer"},
		"unknown":      {func(e *unavail.Entry) { e.OfficerID = 9999 }, "officer"},
		"pastor":       {func(e *unavail.Entry) { e.OfficerID = pastor }, "officer"},
		"bad from":     {func(e *unavail.Entry) { e.From = "12/6/2026" }, "from"},
		"bad to":       {func(e *unavail.Entry) { e.To = "" }, "to"},
		"backwards":    {func(e *unavail.Entry) { e.To = "2026-12-05" }, "to"},
		"ended":        {func(e *unavail.Entry) { e.From, e.To = "2026-11-01", "2026-11-30" }, "to"},
		"too long":     {func(e *unavail.Entry) { e.To = "2027-12-08" }, "to"},
		"no services":  {func(e *unavail.Entry) { e.First = false }, "services"},
		"starts today": {func(e *unavail.Entry) { e.From = today }, ""},
		"started":      {func(e *unavail.Entry) { e.From = "2026-11-01" }, ""},
	}
	for name, c := range cases {
		e := good
		c.edit(&e)
		p, err := unavail.Check(ctx, d, e, today)
		if err != nil {
			t.Fatal(err)
		}
		if c.field == "" {
			if len(p) != 0 {
				t.Errorf("%s: problems %v", name, p)
			}
			continue
		}
		if _, ok := p[c.field]; !ok || len(p) != 1 {
			t.Errorf("%s: problems %v, want one on %s", name, p, c.field)
		}
	}

	// An inactive officer is refused.
	if _, err := d.Exec(`UPDATE officers SET active = 0 WHERE id = ?`, baker); err != nil {
		t.Fatal(err)
	}
	_, err := unavail.Add(ctx, d, good, "admin-ui", today, now)
	var ce *check.Error
	if !errors.As(err, &ce) || ce.Problems["officer"] == "" {
		t.Fatalf("inactive: %v", err)
	}
}

// The database refuses anyone but an active RE or deacon, whatever the
// caller checked.
func TestTrigger(t *testing.T) {
	d := dbtest.Seeded(t)
	_, err := d.Exec(`INSERT INTO unavailability (officer_id, from_date, to_date, first, second, evening, created_at, created_by)
		VALUES (?, '2027-01-03', '2027-01-03', 1, 0, 0, 'x', 'test')`, id(t, d, "Pastor Allen"))
	if err == nil {
		t.Fatal("a TE was marked unavailable")
	}
	_, err = d.Exec(`INSERT INTO unavailability (officer_id, from_date, to_date, first, second, evening, created_at, created_by)
		VALUES (?, '2027-01-03', '2027-01-03', 0, 0, 0, 'x', 'test')`, id(t, d, "Elder Able"))
	if err == nil {
		t.Fatal("an entry with no services was stored")
	}
}

func TestWhoListRemovePrune(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	baker, able := id(t, d, "Deacon Baker"), id(t, d, "Elder Able")
	a := add(t, d, unavail.Entry{OfficerID: baker, From: "2027-01-03", To: "2027-01-03", First: true, Second: true})
	b := add(t, d, unavail.Entry{OfficerID: able, From: "2026-12-01", To: "2027-03-31", Evening: true})
	add(t, d, unavail.Entry{OfficerID: able, From: "2026-12-06", To: "2026-12-06", First: true})

	who, err := unavail.Who(ctx, d, "2027-01-03", unavail.First)
	if err != nil {
		t.Fatal(err)
	}
	if !who[baker] || who[able] || len(who) != 1 {
		t.Errorf("Who first on Jan 3 = %v", who)
	}
	if ok, _ := unavail.Unavailable(ctx, d, able, "2027-03-25", unavail.Evening); !ok {
		t.Error("Able should be unavailable for Maundy Thursday")
	}
	if ok, _ := unavail.Unavailable(ctx, d, able, "2027-04-18", unavail.Evening); ok {
		t.Error("Able's entry should have ended")
	}

	all, err := unavail.List(ctx, d, 0, today)
	if err != nil || len(all) != 3 || all[0].ID != b.ID || all[0].Name != "Elder Able" {
		t.Fatalf("List = %+v, %v", all, err)
	}
	mine, _ := unavail.List(ctx, d, baker, today)
	if len(mine) != 1 || mine[0].ID != a.ID {
		t.Fatalf("List(Baker) = %+v", mine)
	}

	if err := unavail.Remove(ctx, d, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := unavail.Remove(ctx, d, a.ID); !errors.Is(err, unavail.ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}

	// The day after Dec 6, the one-day entry has expired; it goes.
	n, err := unavail.Prune(ctx, d, "2026-12-07")
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
	if left, _ := unavail.List(ctx, d, 0, "2026-12-07"); len(left) != 1 || left[0].ID != b.ID {
		t.Fatalf("after prune: %+v", left)
	}
}
