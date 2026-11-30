package admin_test

import (
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
)

// OFF-5, ACC-8: a team's base roster is saved with one audit entry
// listing the places changed. A man can't appear twice in one list, an
// RE's home position can't hold a deacon, and a refused save changes
// nothing.
func TestSaveTeamRoster(t *testing.T) {
	d := dbtest.Seeded(t)
	want, err := roster.Team(ctx, d, "A")
	if err != nil {
		t.Fatal(err)
	}
	baker := byName(t, d, "Deacon Baker").ID
	s1w7, s1w10 := roster.Slot{ServiceNo: 1, Code: "W7"}, roster.Slot{ServiceNo: 1, Code: "W10"}

	// Baker twice on the 1st-service list; a deacon on Elder Able's L1.
	bad := clone(want)
	bad[s1w10] = baker
	bad[roster.Slot{ServiceNo: 2, Code: "L1"}] = byName(t, d, "Deacon Grant").ID
	p := problems(t, func() error { _, err := admin.SaveTeamRoster(ctx, d, ui, "A", bad, now); return err }())
	if !strings.Contains(p["s1-W10"], "already at W7") || !strings.Contains(p["s2-L1"], "Elder Able's home position") {
		t.Errorf("problems = %v", p)
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 0 {
		t.Errorf("a refused save was logged: %+v", es)
	}

	// Move Baker from W7 to W10 on the same list.
	good := clone(want)
	good[s1w7], good[s1w10] = 0, baker
	cs, err := admin.SaveTeamRoster(ctx, d, ui, "A", good, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Errorf("changes = %+v", cs)
	}
	e := latest(t, d)
	if e.Kind != audit.Roster || e.Subject != "Team A base roster" ||
		e.Detail != "1st W7: Deacon Baker → vacant; 1st W10: Deacon Fisher → Deacon Baker" {
		t.Errorf("audit = %+v", e)
	}
	// Saving again changes nothing and logs nothing.
	if cs, err := admin.SaveTeamRoster(ctx, d, ui, "A", good, now); err != nil || len(cs) != 0 {
		t.Errorf("second save: %+v %v", cs, err)
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 1 {
		t.Errorf("%d audit entries, want 1", len(es))
	}
}

// OFF-2, OFF-3: an inactive deacon may stay where he is, but can't be
// placed anew.
func TestSaveTeamRosterInactive(t *testing.T) {
	d := dbtest.Seeded(t)
	want, _ := roster.Team(ctx, d, "A")
	nash := byName(t, d, "Deacon Nash").ID // inactive in the seed
	if _, err := d.Exec(`UPDATE officers SET active = 0 WHERE name = 'Deacon Baker'`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.SaveTeamRoster(ctx, d, ui, "A", want, now); err != nil {
		t.Errorf("keeping an inactive man in place refused: %v", err)
	}
	want[roster.Slot{ServiceNo: 2, Code: "W10"}] = nash
	p := problems(t, func() error { _, err := admin.SaveTeamRoster(ctx, d, ui, "A", want, now); return err }())
	if !strings.Contains(p["s2-W10"], "inactive") {
		t.Errorf("problems = %v", p)
	}
}

// OFF-5: home positions are saved per RE, can swap, can't be shared,
// and can't take a place a deacon holds. Taking a man off the rosters
// lets his office change (the rule from stage6-04).
func TestSaveHomes(t *testing.T) {
	d := dbtest.Seeded(t)
	able, archer := byName(t, d, "Elder Able"), byName(t, d, "Elder Archer")

	p := problems(t, func() error {
		_, err := admin.SaveHomes(ctx, d, ui, map[int64]string{able.ID: "W1", archer.ID: "W1"}, now)
		return err
	}())
	if len(p) != 1 {
		t.Errorf("shared home: %v", p)
	}
	p = problems(t, func() error { _, err := admin.SaveHomes(ctx, d, ui, map[int64]string{able.ID: "W7"}, now); return err }())
	if !strings.Contains(p[roster.HomeField(able.ID)], "Deacon Baker (Team A 1st-service list)") {
		t.Errorf("deacon's place: %v", p)
	}

	cs, err := admin.SaveHomes(ctx, d, ui, map[int64]string{able.ID: "W1", archer.ID: "L1"}, now)
	if err != nil || len(cs) != 2 {
		t.Fatalf("swap: %+v %v", cs, err)
	}
	if e := latest(t, d); e.Kind != audit.Roster || e.Action != "set home position" || !strings.Contains(e.Detail, "home:") {
		t.Errorf("audit = %+v", e)
	}
	homes, _ := roster.Homes(ctx, d)
	if homes[able.ID] != "W1" || homes[archer.ID] != "L1" {
		t.Errorf("homes = %v", homes)
	}

	// Elder Able can't become a deacon while he has a home position…
	able.Office, able.Team = officer.Deacon, "A"
	if _, err := admin.UpdateOfficer(ctx, d, ui, able, now); err == nil {
		t.Fatal("office changed while on the roster")
	}
	// …and can once it is cleared.
	if _, err := admin.SaveHomes(ctx, d, ui, map[int64]string{able.ID: ""}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.UpdateOfficer(ctx, d, ui, able, now); err != nil {
		t.Errorf("office change after clearing his home: %v", err)
	}
}

// GEN-1, Q2: drafts are rebuilt only when asked; published lineups never.
func TestRebuildDrafts(t *testing.T) {
	d := dbtest.Seeded(t)
	at := now
	if _, err := flow.Generate(ctx, d, at.AddDate(0, 0, -4)); err != nil { // Dec 20: Jan 3 is due
		t.Fatal(err)
	}
	ss, _ := admin.Drafts(ctx, d, at)
	if len(ss) != 2 {
		t.Fatalf("%d drafts", len(ss))
	}
	want, _ := roster.Team(ctx, d, "A")
	want[roster.Slot{ServiceNo: 1, Code: "W7"}] = 0
	if _, err := admin.SaveTeamRoster(ctx, d, ui, "A", want, at); err != nil {
		t.Fatal(err)
	}
	w7 := func() lineup.Assignment {
		as, _ := lineup.Assignments(ctx, d, ss[0].ID)
		for _, a := range as {
			if a.Position.Code == "W7" {
				return a
			}
		}
		return lineup.Assignment{}
	}
	if w7().State != lineup.Assigned {
		t.Error("saving the roster changed a draft by itself")
	}
	rebuilt, err := admin.RebuildDrafts(ctx, d, ui, at)
	if err != nil || len(rebuilt) != 2 {
		t.Fatalf("rebuilt %d: %v", len(rebuilt), err)
	}
	if a := w7(); a.State != lineup.Open || a.UpdatedBy != admin.UI {
		t.Errorf("W7 after rebuild = %+v", a)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	if rebuilt, err := admin.RebuildDrafts(ctx, d, ui, at); err != nil || len(rebuilt) != 0 {
		t.Errorf("published lineups rebuilt: %d %v", len(rebuilt), err)
	}
}

func clone(m map[roster.Slot]int64) map[roster.Slot]int64 {
	c := make(map[roster.Slot]int64, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}
