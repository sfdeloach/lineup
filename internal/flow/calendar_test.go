package flow_test

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/scheduler"
)

// eastern is a local (America/New_York) time.
func eastern(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, lineup.Zone)
	if err != nil {
		panic(err)
	}
	return t
}

func generateAt(t *testing.T, d *sql.DB, now time.Time) []lineup.Service {
	t.Helper()
	ss, err := flow.Generate(context.Background(), d, now)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

// tickFull runs one scheduler tick as serve does: generate, plan, run,
// sweep.
func tickFull(t *testing.T, d *sql.DB, now time.Time) {
	t.Helper()
	s := &scheduler.Scheduler{DB: d, Runs: flow.Jobs(), Now: func() time.Time { return now },
		Log: slog.New(slog.DiscardHandler), Prepare: flow.Prepare(d), Sweep: flow.Sweep(d, nil)}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func holder(t *testing.T, d *sql.DB, s lineup.Service, code string) string {
	t.Helper()
	as, err := lineup.Assignments(context.Background(), d, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if a.Position.Code == code {
			return a.Name
		}
	}
	t.Fatalf("no %s", code)
	return ""
}

// GEN-1, CAL-1, CAL-6: a morning lineup is generated generate_days (14)
// before its service and not before, for its month's team. Evening
// occasions are generated in the same window (CAL-1). Generating again
// makes nothing.
func TestGenerateWindow(t *testing.T) {
	d := dbtest.Seeded(t)
	// Sunday Dec 20, 2026 is the 3rd Sunday (evening); Jan 3, 2027 is 14 days on.
	ss := generateAt(t, d, eastern("2026-12-19 23:59"))
	if len(ss) != 1 || ss[0].Format != "evening" || ss[0].Date != "2026-12-20" || ss[0].Occasion != "2026-12-evening" ||
		ss[0].StartTime != "18:00" || ss[0].DeaconTeam != "B" {
		t.Fatalf("15 days before Jan 3: generated %+v, want only the Dec 20 evening", ss)
	}
	ss = generateAt(t, d, eastern("2026-12-20 00:01"))
	if len(ss) != 2 {
		t.Fatalf("14 days before: generated %d services, want 2", len(ss))
	}
	for i, s := range ss {
		if s.Date != "2027-01-03" || s.Format != "morning" || s.ServiceNo != i+1 || s.DeaconTeam != "A" ||
			s.Status != lineup.Draft || s.Occasion != "2027-01-morning" || s.StartTime != lineup.DefaultMorningTimes[i] {
			t.Errorf("service %d = %+v", i+1, s)
		}
	}
	if got := holder(t, d, ss[1], "L1"); got != "Elder Able" {
		t.Errorf("2nd service L1 = %q, want the RE's home position", got)
	}
	if again := generateAt(t, d, eastern("2026-12-21 09:00")); len(again) != 0 {
		t.Errorf("generated again: %+v", again)
	}
}

// GEN-3: Maundy Thursday is one service from that month's 1st-service list.
func TestGenerateMaundyThursday(t *testing.T) {
	d := dbtest.Seeded(t)
	var maundy []lineup.Service
	for _, s := range generateAt(t, d, eastern("2027-03-12 09:00")) {
		if s.Occasion == "2027-maundy" {
			maundy = append(maundy, s)
		}
	}
	if len(maundy) != 1 || maundy[0].Date != "2027-03-25" || maundy[0].StartTime != "19:00" || maundy[0].DeaconTeam != "A" {
		t.Fatalf("Maundy Thursday = %+v", maundy)
	}
	// W10 is filled on Team A's 1st-service list only.
	if got := holder(t, d, maundy[0], "W10"); got != "Deacon Fisher" {
		t.Errorf("W10 = %q, want Deacon Fisher from the 1st-service list", got)
	}
}

// CAL-3, CAL-6: a moved occasion is generated on its new date, for the
// team of the new date's month.
func TestGenerateMoved(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	if _, err := calendar.Save(ctx, d, calendar.Change{Occurrence: "2027-01-morning", Date: "2027-02-14",
		Format: "morning", Times: []string{"10:00"}}, "test", eastern("2026-12-01 09:00")); err != nil {
		t.Fatal(err)
	}
	if ss := generateAt(t, d, eastern("2026-12-25 09:00")); len(ss) != 0 {
		t.Errorf("generated on the old date: %+v", ss)
	}
	var moved []lineup.Service
	for _, s := range generateAt(t, d, eastern("2027-02-01 09:00")) {
		if s.Occasion == "2027-01-morning" {
			moved = append(moved, s)
		}
	}
	if len(moved) != 1 || moved[0].Date != "2027-02-14" || moved[0].DeaconTeam != "B" || moved[0].StartTime != "10:00" {
		t.Fatalf("moved = %+v", moved)
	}
	if got := holder(t, d, moved[0], "W7"); got != "Deacon Norris" {
		t.Errorf("W7 = %q, want Team B's Deacon Norris", got)
	}
}

// Services already made by hand from the command line for a date are
// taken as the calendar's, not made twice.
func TestGenerateAdoptsHandMade(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes); err != nil {
		t.Fatal(err)
	}
	if ss := generateAt(t, d, eastern("2026-12-21 09:00")); len(ss) != 0 {
		t.Errorf("generated over hand-made services: %+v", ss)
	}
	ss, err := lineup.ForOccasion(ctx, d, "2027-01-morning")
	if err != nil || len(ss) != 2 {
		t.Errorf("hand-made services not adopted: %+v %v", ss, err)
	}
}

// GEN-4, NFR-7: a service added at short notice, after its publish time,
// publishes on the next tick without a "ran late" alert.
func TestGenerateShortNotice(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := eastern("2027-01-18 12:00")
	if _, err := calendar.Save(ctx, d, calendar.Change{Date: "2027-01-24", Format: "morning",
		Times: []string{"10:00"}}, "test", now); err != nil {
		t.Fatal(err)
	}
	tickFull(t, d, now)
	ss, err := lineup.Services(ctx, d, "2027-01-24")
	if err != nil || len(ss) != 1 || ss[0].Status != lineup.Published {
		t.Fatalf("added service = %+v %v", ss, err)
	}
	as, err := alert.Open(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		t.Errorf("alert: %s %s", a.Kind, a.Message)
	}
}
