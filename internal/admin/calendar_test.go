package admin_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
)

func services(t *testing.T, d *sql.DB, day string) []lineup.Service {
	t.Helper()
	ss, err := lineup.Services(ctx, d, day)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

// CAL-3, CAL-5, ACC-8: changing a published service is refused until
// confirmed, with nothing changed or logged; confirmed, it cancels the
// lineup, tells the men and generates the new date. Each change is in the
// audit log; going back to the rule is too.
func TestChangeOccasion(t *testing.T) {
	d := dbtest.Seeded(t)
	// Dec 24: Jan 3 is within 14 days. Generate and publish it.
	if _, err := flow.Generate(ctx, d, now); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Publish(ctx, d, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	before, _ := outbox.List(ctx, d)
	move := calendar.Change{Date: "2027-01-02", Format: "morning", Times: []string{"10:00"}}

	err := admin.ChangeOccasion(ctx, d, ui, "2027-01-morning", move, false, now)
	var nc *admin.NeedsConfirm
	if !errors.As(err, &nc) || len(nc.Impact.Published) != 2 || nc.Impact.Men != 26 {
		t.Fatalf("unconfirmed change: %v", err)
	}
	if ss := services(t, d, "2027-01-03"); ss[0].Status != lineup.Published {
		t.Error("an unconfirmed change cancelled the lineup")
	}
	if after, _ := outbox.List(ctx, d); len(after) != len(before) {
		t.Error("an unconfirmed change queued messages")
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 0 {
		t.Errorf("an unconfirmed change was logged: %+v", es)
	}

	if err := admin.ChangeOccasion(ctx, d, ui, "2027-01-morning", move, true, now); err != nil {
		t.Fatal(err)
	}
	if ss := services(t, d, "2027-01-03"); ss[0].Status != lineup.Cancelled {
		t.Error("confirmed change didn't cancel the old lineup")
	}
	if ss := services(t, d, "2027-01-02"); len(ss) != 1 || ss[0].Status != lineup.Draft || ss[0].StartTime != "10:00" {
		t.Errorf("new date: %+v", ss)
	}
	e := latest(t, d)
	if e.Kind != audit.Calendar || e.Action != "change" || !strings.Contains(e.Subject, "2027-01-morning") ||
		e.Detail != "status: by the rule → changed; date: 2027-01-03 → 2027-01-02; times: 09:30, 11:00 → 10:00" {
		t.Errorf("audit = %+v", e)
	}

	// Saving the rule's own values puts it back on the rule; the new
	// draft just goes, so no confirmation is needed.
	rule := calendar.Change{Date: "2027-01-03", Format: "morning", Times: []string{"09:30", "11:00"}}
	if err := admin.ChangeOccasion(ctx, d, ui, "2027-01-morning", rule, false, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "reset" {
		t.Errorf("audit = %+v", e)
	}
	if ss := services(t, d, "2027-01-02"); len(ss) != 0 {
		t.Errorf("Jan 2 draft left: %+v", ss)
	}
	if got := len(services(t, d, "2027-01-03")); got != 4 { // 2 cancelled, 2 new drafts
		t.Errorf("Jan 3 has %d services, want 4", got)
	}

	// Refused: a field problem, and a change to the past.
	p := problems(t, admin.ChangeOccasion(ctx, d, ui, "2027-02-morning",
		calendar.Change{Date: "2026-12-01", Format: "morning", Times: []string{"9"}}, false, now))
	if p["date"] == "" || p["time1"] == "" {
		t.Errorf("problems = %v", p)
	}
	if err := admin.ChangeOccasion(ctx, d, ui, "nope", rule, false, now); !errors.Is(err, calendar.ErrNotFound) {
		t.Errorf("unknown key: %v", err)
	}
}

// CAL-3: an added service is generated at once if it's near, and can be
// removed; a rule service can be cancelled and reset.
func TestAddRemoveCancelReset(t *testing.T) {
	d := dbtest.Seeded(t)
	key, err := admin.AddService(ctx, d, ui, calendar.Change{Date: "2026-12-31", Format: "morning", Times: []string{"19:00"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if ss := services(t, d, "2026-12-31"); len(ss) != 1 || ss[0].Occasion != key {
		t.Fatalf("added: %+v", ss)
	}
	if e := latest(t, d); e.Action != "add" {
		t.Errorf("audit = %+v", e)
	}
	if err := admin.RemoveService(ctx, d, ui, key, false, now); err != nil {
		t.Fatal(err)
	}
	if ss := services(t, d, "2026-12-31"); len(ss) != 0 {
		t.Errorf("after remove: %+v", ss)
	}

	if err := admin.ChangeOccasion(ctx, d, ui, "2027-03-morning", calendar.Change{Cancelled: true}, false, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "cancel" || e.Detail != "status: by the rule → cancelled" {
		t.Errorf("audit = %+v", e)
	}
	if err := admin.ResetOccasion(ctx, d, ui, "2027-03-morning", false, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "reset" {
		t.Errorf("audit = %+v", e)
	}
}

// CAL-4, ACC-8: Ligonier Sunday is logged, moves that year's morning,
// and a refused date changes nothing.
func TestSetLigonier(t *testing.T) {
	d := dbtest.Seeded(t)
	if err := admin.SetLigonier(ctx, d, ui, 2027, "2027-03-07", false, now); err != nil {
		t.Fatal(err)
	}
	e := latest(t, d)
	if e.Kind != audit.Calendar || e.Subject != "Ligonier Sunday 2027" || e.Detail != "date: (none) → 2027-03-07" {
		t.Errorf("audit = %+v", e)
	}
	o, err := calendar.Find(ctx, d, calendar.Defaults{Morning: []string{"09:30", "11:00"}, Evening: "18:00", Maundy: "19:00"}, "2027-03-morning")
	if err != nil || o.Date != "2027-03-14" {
		t.Errorf("March morning = %+v %v", o, err)
	}
	p := problems(t, admin.SetLigonier(ctx, d, ui, 2027, "2027-03-08", false, now))
	if p["date"] == "" {
		t.Errorf("problems = %v", p)
	}
}
