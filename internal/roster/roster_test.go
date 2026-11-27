package roster_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
)

func mk(t *testing.T, d *sql.DB, name string, office officer.Office, team string) int64 {
	t.Helper()
	email := strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@example.org"
	o, err := officer.Create(context.Background(), d, officer.Officer{
		Name: name, Office: office, Team: team, Active: true, Email: email,
	})
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

// OFF-4: TEs can never be placed in morning positions 1–10.
func TestTENeverInMorningPositions(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	te := mk(t, d, "Pastor Allen", officer.TE, "")
	if err := roster.SetHome(ctx, d, te, "L1"); err == nil {
		t.Error("TE home position: want error")
	}
	if err := roster.SetSlot(ctx, d, "A", 1, "L1", te); err == nil {
		t.Error("TE in base roster: want error")
	}
}

// OFF-5: REs hold home positions; deacons hold roster slots; not the
// other way round.
func TestOfficeDecidesHowPlaced(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	re := mk(t, d, "Elder Able", officer.RE, "")
	dc := mk(t, d, "Deacon Baker", officer.Deacon, "A")
	if err := roster.SetHome(ctx, d, dc, "L1"); err == nil {
		t.Error("deacon home position: want error")
	}
	if err := roster.SetSlot(ctx, d, "A", 1, "L1", re); err == nil {
		t.Error("RE in a deacon slot: want error")
	}
}

// OFF-5: an RE's home position is entered once and appears in both base
// rosters and both service lists.
func TestHomeAppearsInBothRosters(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	re := mk(t, d, "Elder Able", officer.RE, "")
	if err := roster.SetHome(ctx, d, re, "L3"); err != nil {
		t.Fatal(err)
	}
	for _, team := range roster.Teams {
		for svc := 1; svc <= 2; svc++ {
			es, err := roster.List(ctx, d, team, svc)
			if err != nil {
				t.Fatal(err)
			}
			if len(es) != 20 {
				t.Fatalf("team %s service %d: %d entries, want 20", team, svc, len(es))
			}
			for _, e := range es {
				isL3 := e.Position.Code == "L3"
				if isL3 && (e.OfficerID != re || !e.Home) {
					t.Errorf("team %s service %d: L3 = %+v, want Elder Able (home)", team, svc, e)
				}
				if !isL3 && e.OfficerID != 0 {
					t.Errorf("team %s service %d: %s unexpectedly filled", team, svc, e.Position.Code)
				}
			}
		}
	}

	// Moving his home position moves it everywhere; one RE, one home.
	if err := roster.SetHome(ctx, d, re, "W4"); err != nil {
		t.Fatal(err)
	}
	es, _ := roster.List(ctx, d, "B", 2)
	for _, e := range es {
		if (e.Position.Code == "W4") != (e.OfficerID == re) {
			t.Errorf("after move: %s officer %d", e.Position.Code, e.OfficerID)
		}
	}
}

// A position can't be both an RE's home and a deacon's slot.
func TestHomeAndSlotConflict(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	re := mk(t, d, "Elder Able", officer.RE, "")
	re2 := mk(t, d, "Elder Archer", officer.RE, "")
	dc := mk(t, d, "Deacon Baker", officer.Deacon, "A")

	if err := roster.SetHome(ctx, d, re, "L1"); err != nil {
		t.Fatal(err)
	}
	if err := roster.SetSlot(ctx, d, "B", 2, "L1", dc); err == nil {
		t.Error("deacon slot on an RE home position: want error")
	}
	if err := roster.SetSlot(ctx, d, "A", 1, "W9", dc); err != nil {
		t.Fatal(err)
	}
	if err := roster.SetHome(ctx, d, re2, "W9"); err == nil {
		t.Error("RE home on a deacon's slot: want error")
	}
	if err := roster.SetHome(ctx, d, re2, "L1"); err == nil {
		t.Error("two REs with the same home position: want error")
	}
}

// OFF-5: no man appears twice in one service.
func TestNoManTwiceInOneService(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	dc := mk(t, d, "Deacon Baker", officer.Deacon, "A")
	if err := roster.SetSlot(ctx, d, "A", 1, "W7", dc); err != nil {
		t.Fatal(err)
	}
	if err := roster.SetSlot(ctx, d, "A", 1, "W8", dc); err == nil {
		t.Error("same deacon twice on one service list: want error")
	}
	// The other service list, or the other team's roster, is fine.
	if err := roster.SetSlot(ctx, d, "A", 2, "W8", dc); err != nil {
		t.Errorf("2nd service: %v", err)
	}
	if err := roster.SetSlot(ctx, d, "B", 1, "W8", dc); err != nil {
		t.Errorf("team B roster: %v", err)
	}
}

// OFF-2: only active officers can be placed, and an officer deactivated
// later shows as vacant.
func TestInactiveOfficers(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	dc := mk(t, d, "Deacon Baker", officer.Deacon, "A")
	re := mk(t, d, "Elder Able", officer.RE, "")
	if err := roster.SetSlot(ctx, d, "A", 1, "W7", dc); err != nil {
		t.Fatal(err)
	}
	if err := roster.SetHome(ctx, d, re, "L1"); err != nil {
		t.Fatal(err)
	}
	if err := officer.SetActive(ctx, d, dc, false); err != nil {
		t.Fatal(err)
	}
	if err := officer.SetActive(ctx, d, re, false); err != nil {
		t.Fatal(err)
	}

	es, err := roster.List(ctx, d, "A", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.OfficerID != 0 {
			t.Errorf("%s shows inactive officer %q", e.Position.Code, e.Name)
		}
	}

	if err := roster.SetSlot(ctx, d, "A", 2, "W7", dc); err == nil {
		t.Error("placing an inactive deacon: want error")
	}
	if err := roster.SetHome(ctx, d, re, "L2"); err == nil {
		t.Error("home for an inactive RE: want error")
	}
}

func TestClearSlotLeavesVacant(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	dc := mk(t, d, "Deacon Baker", officer.Deacon, "A")
	if err := roster.SetSlot(ctx, d, "A", 1, "W7", dc); err != nil {
		t.Fatal(err)
	}
	if err := roster.ClearSlot(ctx, d, "A", 1, "W7"); err != nil {
		t.Fatal(err)
	}
	es, _ := roster.List(ctx, d, "A", 1)
	for _, e := range es {
		if e.OfficerID != 0 {
			t.Errorf("%s still filled", e.Position.Code)
		}
	}
}
