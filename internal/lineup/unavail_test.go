package lineup_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/unavail"
)

func markUnavailable(t *testing.T, d *sql.DB, name string, e unavail.Entry) (int64, unavail.Entry) {
	t.Helper()
	o, err := officer.ByName(context.Background(), d, name)
	if err != nil {
		t.Fatal(err)
	}
	e.OfficerID = o.ID
	e, err = unavail.Add(context.Background(), d, e, "test", "2026-12-01", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return o.ID, e
}

func holder(t *testing.T, d *sql.DB, s lineup.Service, code string) lineup.Assignment {
	t.Helper()
	for _, a := range assignments(t, d, s) {
		if a.Position.Code == code {
			return a
		}
	}
	t.Fatalf("no %s", code)
	return lineup.Assignment{}
}

// GEN-2: a man unavailable for a service generates open there, and only
// there; the base roster is unchanged. Rebuilding a draft applies it too.
func TestUnavailableGeneratesOpen(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	able, _ := markUnavailable(t, d, "Elder Able", unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true})
	baker, _ := markUnavailable(t, d, "Deacon Baker", unavail.Entry{From: "2027-01-01", To: "2027-01-31", Evening: true})

	ss := generate(t, d, "2027-01-03")
	if a := holder(t, d, ss[0], "L1"); a.State != lineup.Open || a.OfficerID != 0 {
		t.Errorf("1st service L1 = %s %q, want open", a.State, a.Name)
	}
	if a := holder(t, d, ss[1], "L1"); a.OfficerID != able || a.State != lineup.Assigned {
		t.Errorf("2nd service L1 = %s %q, want Elder Able", a.State, a.Name)
	}
	// An evening-only entry leaves the morning alone.
	if a := holder(t, d, ss[0], "W7"); a.OfficerID != baker {
		t.Errorf("W7 = %q, want Deacon Baker", a.Name)
	}
	// The base roster still has him.
	es, err := roster.List(ctx, d, "A", 1)
	if err != nil {
		t.Fatal(err)
	}
	if es[0].Position.Code != "L1" || es[0].OfficerID != able {
		t.Errorf("roster L1 = %+v", es[0])
	}

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lineup.RebuildDraft(ctx, tx, ss[0].ID, "admin-ui"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if a := holder(t, d, ss[0], "L1"); a.OfficerID != 0 {
		t.Errorf("rebuilt L1 = %q, want open", a.Name)
	}
}

// Maundy Thursday counts as evening (OFF-7).
func TestUnavailableMaundyThursday(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	able, _ := markUnavailable(t, d, "Elder Able", unavail.Entry{From: "2027-03-25", To: "2027-03-25", Evening: true})
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	date, _ := lineup.ParseDate("2027-03-25")
	ss, err := lineup.GenerateMorningTx(ctx, tx, date, []string{"19:00"}, "2027-maundy")
	if err != nil {
		t.Fatal(err)
	}
	as, err := lineup.Assignments(ctx, tx, ss[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if a.OfficerID == able {
			t.Errorf("Elder Able placed at %s on Maundy Thursday", a.Position.Code)
		}
	}
}

// Removing unavailability puts him back in a draft where his place is
// still open, and nowhere else.
func TestRestoreDraft(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	able, e := markUnavailable(t, d, "Elder Able", unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true})
	ss := generate(t, d, "2027-01-03")

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Still unavailable: nothing.
	if put, err := lineup.RestoreDraft(ctx, tx, ss[0].ID, able, "admin-ui"); err != nil || len(put) != 0 {
		t.Fatalf("restore while unavailable = %v, %v", put, err)
	}
	if err := unavail.Remove(ctx, tx, e.ID); err != nil {
		t.Fatal(err)
	}
	put, err := lineup.RestoreDraft(ctx, tx, ss[0].ID, able, "admin-ui")
	if err != nil || len(put) != 1 || put[0] != "L1" {
		t.Fatalf("restore = %v, %v", put, err)
	}
	// Already serving in the 2nd service: nothing more.
	if put, err := lineup.RestoreDraft(ctx, tx, ss[1].ID, able, "admin-ui"); err != nil || len(put) != 0 {
		t.Fatalf("restore 2nd = %v, %v", put, err)
	}
	a, err := lineup.GetAssignment(ctx, tx, holderID(t, ctx, tx, ss[0].ID, "L1"))
	if err != nil || a.OfficerID != able || a.State != lineup.Assigned || a.UpdatedBy != "admin-ui" {
		t.Fatalf("L1 = %+v, %v", a, err)
	}
	var events int
	if err := tx.QueryRow(`SELECT count(*) FROM assignment_events WHERE assignment_id = ? AND from_state = 'open' AND to_state = 'assigned'`, a.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events = %d, %v", events, err)
	}
}

func holderID(t *testing.T, ctx context.Context, tx *sql.Tx, serviceID int64, code string) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT a.id FROM assignments a JOIN positions p ON p.id = a.position_id
		WHERE a.service_id = ? AND p.code = ?`, serviceID, code).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
