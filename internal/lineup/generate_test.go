package lineup_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/seed"
)

// seeded returns a database loaded with the repository's invented seed.
func seeded(t *testing.T) *sql.DB {
	t.Helper()
	d := dbtest.New(t)
	f, err := os.Open("../../testdata/seed.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := seed.Load(context.Background(), d, f); err != nil {
		t.Fatal(err)
	}
	return d
}

func generate(t *testing.T, d *sql.DB, day string) []lineup.Service {
	t.Helper()
	date, err := lineup.ParseDate(day)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

func assignments(t *testing.T, d *sql.DB, s lineup.Service) []lineup.Assignment {
	t.Helper()
	as, err := lineup.Assignments(context.Background(), d, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

// CAL-6: odd months → Team A, even months → Team B, by the actual date.
func TestDeaconTeam(t *testing.T) {
	cases := map[string]string{
		"2027-01-03": "A", "2027-02-07": "B", "2027-03-07": "A", "2027-04-04": "B",
		"2027-05-02": "A", "2027-06-06": "B", "2027-07-04": "A", "2027-08-01": "B",
		"2027-09-05": "A", "2027-10-03": "B", "2027-11-07": "A", "2027-12-05": "B",
		// A morning service moved from March into April takes April's team.
		"2027-04-01": "B",
	}
	for day, want := range cases {
		date, err := lineup.ParseDate(day)
		if err != nil {
			t.Fatal(err)
		}
		if got := lineup.DeaconTeam(date); got != want {
			t.Errorf("%s: team %s, want %s", day, got, want)
		}
	}
}

// GEN-1, OFF-5, OFF-6: one communion Sunday generates both services from
// the Team A base roster.
func TestGenerateMorningFromBaseRoster(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")

	if len(ss) != 2 {
		t.Fatalf("got %d services, want 2", len(ss))
	}
	for i, s := range ss {
		if s.ServiceNo != i+1 || s.DeaconTeam != "A" || s.Format != "morning" || s.Status != "draft" {
			t.Errorf("service %d = %+v", i, s)
		}
		want, err := roster.List(ctx, d, "A", s.ServiceNo)
		if err != nil {
			t.Fatal(err)
		}
		as := assignments(t, d, s)
		if len(as) != 20 {
			t.Fatalf("service %d: %d assignments, want 20", s.ServiceNo, len(as))
		}
		for j, a := range as {
			w := want[j]
			if a.Position.Code != w.Position.Code || a.OfficerID != w.OfficerID {
				t.Errorf("service %d %s: got %q, base roster has %q", s.ServiceNo, a.Position.Code, a.Name, w.Name)
			}
			wantState := lineup.Assigned
			if w.OfficerID == 0 {
				wantState = lineup.Open
			}
			if a.State != wantState || a.UpdatedBy != lineup.ActorSystem {
				t.Errorf("service %d %s: state %s by %s, want %s by system",
					s.ServiceNo, a.Position.Code, a.State, a.UpdatedBy, wantState)
			}
		}
	}

	// OFF-6: the vacant base-roster slot (Team A, 2nd service, W10) is open.
	for _, a := range assignments(t, d, ss[1]) {
		if a.Position.Code == "W10" && (a.State != lineup.Open || a.OfficerID != 0) {
			t.Errorf("2nd service W10 = %s %q, want open", a.State, a.Name)
		}
	}
}

// OFF-5: each RE is in his home position in both services.
func TestREHomeInBothServices(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")
	first, second := assignments(t, d, ss[0]), assignments(t, d, ss[1])

	res := 0
	for i := range first {
		o, err := officer.Get(ctx, d, first[i].OfficerID)
		if err != nil || o.Office != officer.RE {
			continue
		}
		res++
		if second[i].OfficerID != o.ID {
			t.Errorf("%s: %s in 1st service, %q in 2nd", first[i].Position.Code, o.Name, second[i].Name)
		}
	}
	if res != 13 {
		t.Errorf("%d REs placed, want 13", res)
	}
}

// OFF-4, OFF-5: no TE serves, and no man appears twice in one service.
func TestNoTEsAndNoDuplicates(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	for _, s := range generate(t, d, "2027-01-03") {
		seen := map[int64]string{}
		for _, a := range assignments(t, d, s) {
			if a.OfficerID == 0 {
				continue
			}
			if prev, dup := seen[a.OfficerID]; dup {
				t.Errorf("service %d: %s in %s and %s", s.ServiceNo, a.Name, prev, a.Position.Code)
			}
			seen[a.OfficerID] = a.Position.Code
			o, _ := officer.Get(ctx, d, a.OfficerID)
			if o.Office == officer.TE {
				t.Errorf("service %d %s: TE %s placed", s.ServiceNo, a.Position.Code, o.Name)
			}
		}
	}
}

// OFF-2: an officer deactivated after being placed in the base roster
// generates as an open position.
func TestDeactivatedOfficerGeneratesOpen(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	baker, err := officer.ByName(ctx, d, "Deacon Baker")
	if err != nil {
		t.Fatal(err)
	}
	if err := officer.SetActive(ctx, d, baker.ID, false); err != nil {
		t.Fatal(err)
	}
	ss := generate(t, d, "2027-01-03")
	for _, a := range assignments(t, d, ss[0]) {
		if a.Position.Code == "W7" && (a.State != lineup.Open || a.OfficerID != 0) {
			t.Errorf("W7 = %s %q, want open", a.State, a.Name)
		}
		if a.OfficerID == baker.ID {
			t.Errorf("inactive Deacon Baker placed at %s", a.Position.Code)
		}
	}
}

// GEN-1: a lineup is built from the base roster, never from the previous
// lineup. Edit January's lineup; March is unaffected.
func TestEditingOneLineupDoesNotAffectTheNext(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	jan := generate(t, d, "2027-01-03")

	mercer, err := officer.ByName(ctx, d, "Deacon Mercer")
	if err != nil {
		t.Fatal(err)
	}
	// Admin edits aren't built yet, so edit January directly: open L1,
	// and put Deacon Mercer in W7.
	if _, err := d.ExecContext(ctx, `
		UPDATE assignments SET officer_id = NULL, state = 'open', updated_by = 'test'
		WHERE service_id = ? AND position_id = (SELECT id FROM positions WHERE code = 'L1')`, jan[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		UPDATE assignments SET officer_id = ?, updated_by = 'test'
		WHERE service_id = ? AND position_id = (SELECT id FROM positions WHERE code = 'W7')`, mercer.ID, jan[0].ID); err != nil {
		t.Fatal(err)
	}

	mar := generate(t, d, "2027-03-07")
	want, _ := roster.List(ctx, d, "A", 1)
	for i, a := range assignments(t, d, mar[0]) {
		if a.OfficerID != want[i].OfficerID {
			t.Errorf("March %s = %q, want base roster's %q", a.Position.Code, a.Name, want[i].Name)
		}
	}
}

// CAL-6, OFF-5: an even month uses the Team B roster; RE homes are the same.
func TestEvenMonthUsesTeamB(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	ss := generate(t, d, "2027-02-07")
	for _, s := range ss {
		if s.DeaconTeam != "B" {
			t.Errorf("service %d team %s, want B", s.ServiceNo, s.DeaconTeam)
		}
		want, _ := roster.List(ctx, d, "B", s.ServiceNo)
		for i, a := range assignments(t, d, s) {
			if a.OfficerID != want[i].OfficerID || a.OfficerID == 0 {
				t.Errorf("service %d %s = %q, want %q", s.ServiceNo, a.Position.Code, a.Name, want[i].Name)
			}
		}
	}
}

// Generating the same date twice is refused and changes nothing.
func TestRegenerateRefused(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	generate(t, d, "2027-01-03")
	date, _ := lineup.ParseDate("2027-01-03")
	_, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes)
	if !errors.Is(err, lineup.ErrServiceExists) {
		t.Fatalf("err = %v, want ErrServiceExists", err)
	}
	var services, assigns int
	d.QueryRowContext(ctx, `SELECT count(*) FROM services`).Scan(&services)
	d.QueryRowContext(ctx, `SELECT count(*) FROM assignments`).Scan(&assigns)
	if services != 2 || assigns != 40 {
		t.Errorf("after refused regenerate: %d services, %d assignments; want 2, 40", services, assigns)
	}
}

// CRC-1: every generated assignment has a first event recording who set
// its state and when.
func TestGenerateRecordsEvents(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	generate(t, d, "2027-01-03")
	var n, bad int
	d.QueryRowContext(ctx, `SELECT count(*) FROM assignment_events`).Scan(&n)
	d.QueryRowContext(ctx, `
		SELECT count(*) FROM assignment_events e JOIN assignments a ON a.id = e.assignment_id
		WHERE e.from_state IS NOT NULL OR e.to_state <> a.state OR e.actor <> 'system'
		   OR coalesce(e.officer_id, 0) <> coalesce(a.officer_id, 0) OR e.at = ''`).Scan(&bad)
	if n != 40 || bad != 0 {
		t.Errorf("%d events (%d inconsistent), want 40 (0)", n, bad)
	}
}

func TestGenerateRejectsBadInput(t *testing.T) {
	d := seeded(t)
	if _, err := lineup.ParseDate("01/03/2027"); err == nil {
		t.Error("bad date format: want error")
	}
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(context.Background(), d, date, []string{"08:00", "09:30", "11:00"}); err == nil {
		t.Error("3 morning services: want error")
	}
	if _, err := lineup.GenerateMorning(context.Background(), d, date, []string{"9:30am"}); err == nil {
		t.Error("bad start time: want error")
	}
}

// GEN-1, Q2 (stage6-05): a draft can be built again from the roster as
// it now stands. The service and its day-of lead stay; a published
// lineup can't be rebuilt.
func TestRebuildDraft(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorningTx(ctx, tx, date, lineup.DefaultMorningTimes, "2027-01-morning")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := ss[0]
	if s.Occasion != "2027-01-morning" || s.CreatedAt == "" {
		t.Errorf("service = %+v", s)
	}
	if got, err := lineup.ForOccasion(ctx, d, "2027-01-morning"); err != nil || len(got) != 2 {
		t.Errorf("ForOccasion: %d services, %v", len(got), err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE services SET day_of_lead_id =
		(SELECT id FROM officers WHERE name = 'Elder Archer') WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	// Deacon Baker leaves W7 on the Team A 1st-service list.
	if err := roster.ClearSlot(ctx, d, "A", 1, "W7"); err != nil {
		t.Fatal(err)
	}
	tx, _ = d.BeginTx(ctx, nil)
	if err := lineup.RebuildDraft(ctx, tx, s.ID, "admin-ui"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	as := assignments(t, d, s)
	if len(as) != 20 {
		t.Fatalf("%d positions after rebuild", len(as))
	}
	for _, a := range as {
		if a.Position.Code == "W7" && (a.State != lineup.Open || a.OfficerID != 0) {
			t.Errorf("W7 after rebuild: %+v", a)
		}
	}
	var lead string
	d.QueryRowContext(ctx, `SELECT o.name FROM services s JOIN officers o ON o.id = s.day_of_lead_id WHERE s.id = ?`, s.ID).Scan(&lead)
	if lead != "Elder Archer" {
		t.Errorf("lead after rebuild = %q", lead)
	}
	if drafts, err := lineup.Drafts(ctx, d, "2027-01-01"); err != nil || len(drafts) != 2 {
		t.Errorf("Drafts: %d, %v", len(drafts), err)
	}

	if _, err := d.ExecContext(ctx, `UPDATE services SET status = 'published' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	tx, _ = d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if err := lineup.RebuildDraft(ctx, tx, s.ID, "admin-ui"); !errors.Is(err, lineup.ErrNotDraft) {
		t.Errorf("rebuilding a published lineup: %v", err)
	}
}

// CAL-5: a cancelled service doesn't hold its date.
func TestGenerateOverCancelled(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")
	if _, err := d.ExecContext(ctx, `UPDATE services SET status = 'cancelled' WHERE date = ?`, ss[0].Date); err != nil {
		t.Fatal(err)
	}
	generate(t, d, "2027-01-03")
}
