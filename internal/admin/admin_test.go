package admin_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

var (
	ctx = context.Background()
	ui  = admin.Actor{By: admin.UI}
	now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
)

func byName(t *testing.T, d *sql.DB, name string) officer.Officer {
	t.Helper()
	o, err := officer.ByName(ctx, d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func latest(t *testing.T, d *sql.DB) audit.Entry {
	t.Helper()
	es, err := audit.List(ctx, d, 1)
	if err != nil || len(es) == 0 {
		t.Fatalf("no audit entry: %v", err)
	}
	return es[0]
}

func problems(t *testing.T, err error) check.Problems {
	t.Helper()
	var ce *check.Error
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *check.Error", err)
	}
	return ce.Problems
}

// OFF-1, ACC-8: creating and editing an officer is logged with what
// changed; email and mobile only as changed.
func TestOfficerCreateUpdate(t *testing.T) {
	d := dbtest.New(t)
	o, err := admin.CreateOfficer(ctx, d, ui, officer.Officer{Name: "Deacon Quill", Office: officer.Deacon, Team: "A",
		Email: "deacon.quill@example.org", Mobile: "407-555-0144"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Active || o.Mobile != "+14075550144" {
		t.Errorf("created %+v", o)
	}
	e := latest(t, d)
	if e.Actor != admin.UI || e.Kind != audit.Officer || e.SubjectID != o.ID || e.Action != "create" ||
		e.Detail != "name: (none) → Deacon Quill; office: (none) → DEACON; team: (none) → A; email added; mobile added" {
		t.Errorf("create entry %+v", e)
	}

	o.Name, o.Team, o.Mobile = "Deacon Quillen", "B", ""
	if o, err = admin.UpdateOfficer(ctx, d, ui, o, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "update" || e.Detail != "name: Deacon Quill → Deacon Quillen; team: A → B; mobile removed" {
		t.Errorf("update entry %+v", e)
	}
	n := len(must(audit.List(ctx, d, 100)))
	if _, err := admin.UpdateOfficer(ctx, d, ui, o, now); err != nil {
		t.Fatal(err)
	}
	if len(must(audit.List(ctx, d, 100))) != n {
		t.Error("an edit that changed nothing was logged")
	}

	_, err = admin.CreateOfficer(ctx, d, ui, officer.Officer{Name: "Elder Rook", Office: officer.RE, Email: "DEACON.QUILL@example.org"}, now)
	if problems(t, err)["email"] == "" {
		t.Errorf("email in use: %v", err)
	}
	if len(must(audit.List(ctx, d, 100))) != n {
		t.Error("a refused create was logged")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// OFF-4, OFF-5: office and team can't change while he's on a base roster
// or holds an upcoming position; name, email and mobile still can.
func TestOfficeChangeBlocked(t *testing.T) {
	d := dbtest.Seeded(t)
	baker := byName(t, d, "Deacon Baker") // on Team A's roster
	baker.Office, baker.Team = officer.RE, ""
	_, err := admin.UpdateOfficer(ctx, d, ui, baker, now)
	if p := problems(t, err); !strings.Contains(p["office"], "base rosters") {
		t.Errorf("problems %v", p)
	}
	baker = byName(t, d, "Deacon Baker")
	baker.Team = "B"
	if p := problems(t, func() error { _, err := admin.UpdateOfficer(ctx, d, ui, baker, now); return err }()); p["team"] == "" {
		t.Errorf("team change: problems %v", p)
	}
	baker = byName(t, d, "Deacon Baker")
	baker.Name = "Deacon Bakerson"
	if _, err := admin.UpdateOfficer(ctx, d, ui, baker, now); err != nil {
		t.Errorf("rename: %v", err)
	}

	// A TE on no roster: blocked only once he holds an upcoming position.
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes); err != nil {
		t.Fatal(err)
	}
	allen := byName(t, d, "Pastor Allen")
	allen.Office = officer.RE
	if _, err := admin.UpdateOfficer(ctx, d, ui, allen, now); err != nil {
		t.Errorf("TE to RE, no commitments: %v", err)
	}
	able := byName(t, d, "Elder Able") // L1 home position, and serving
	able.Office = officer.TE
	p := problems(t, func() error { _, err := admin.UpdateOfficer(ctx, d, ui, able, now); return err }())
	if !strings.Contains(p["office"], "base rosters") || !strings.Contains(p["office"], "2 upcoming positions") {
		t.Errorf("problems %v", p)
	}
}

// OFF-3, ACC-3, ACC-8: deactivating is logged; the last administrator is
// refused and nothing is logged.
func TestDeactivateReactivate(t *testing.T) {
	d := dbtest.Seeded(t)
	baker := byName(t, d, "Deacon Baker")
	dz, err := admin.DeactivateOfficer(ctx, d, ui, baker.ID, now)
	if err != nil || dz.Officer.Active {
		t.Fatalf("Deactivate = %+v, %v", dz, err)
	}
	if e := latest(t, d); e.Action != "deactivate" || !strings.HasPrefix(e.Detail, "active: yes → no; 0 positions opened") {
		t.Errorf("entry %+v", e)
	}
	if err := admin.ReactivateOfficer(ctx, d, ui, baker.ID, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "reactivate" || !byName(t, d, "Deacon Baker").Active {
		t.Errorf("entry %+v", e)
	}

	able := byName(t, d, "Elder Able")
	if err := admin.Grant(ctx, d, ui, person.OfficerRef(able.ID), access.Admin, now); err != nil {
		t.Fatal(err)
	}
	avery, _ := staff.ByName(ctx, d, "Admin Avery")
	if err := admin.SetStaffActive(ctx, d, ui, avery.ID, false, now); err != nil {
		t.Fatal(err)
	}
	n := len(must(audit.List(ctx, d, 100)))
	if _, err := admin.DeactivateOfficer(ctx, d, ui, able.ID, now); !errors.Is(err, access.ErrLastAdmin) {
		t.Errorf("last admin: err = %v", err)
	}
	if err := admin.Revoke(ctx, d, ui, person.OfficerRef(able.ID), access.Admin, now); !errors.Is(err, access.ErrLastAdmin) {
		t.Errorf("revoke last admin: err = %v", err)
	}
	if len(must(audit.List(ctx, d, 100))) != n {
		t.Error("refused changes were logged")
	}
}

// ACC-3, OFF-9, ACC-8: grants and revokes are logged; viewer is staff
// only; granting twice logs once.
func TestRoles(t *testing.T) {
	d := dbtest.Seeded(t)
	able := person.OfficerRef(byName(t, d, "Elder Able").ID)
	if err := admin.Grant(ctx, d, ui, able, access.Viewer, now); !errors.Is(err, access.ErrViewerNotStaff) {
		t.Errorf("viewer to an officer: err = %v", err)
	}
	if err := admin.Grant(ctx, d, ui, able, access.Admin, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Kind != audit.Role || e.Action != "grant admin" || e.Subject != "Elder Able" || e.Detail != able.String() {
		t.Errorf("entry %+v", e)
	}
	n := len(must(audit.List(ctx, d, 100)))
	if err := admin.Grant(ctx, d, ui, able, access.Admin, now); err != nil || len(must(audit.List(ctx, d, 100))) != n {
		t.Errorf("second grant: %v, logged again", err)
	}
	if err := admin.Revoke(ctx, d, ui, able, access.Admin, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Action != "revoke admin" {
		t.Errorf("entry %+v", e)
	}
}

// DAY-1, ACC-8: the default lead and a service's own lead are logged by
// name; an inactive officer can't lead.
func TestLeads(t *testing.T) {
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	archer := byName(t, d, "Elder Archer")
	if err := admin.SetDefaultLead(ctx, d, ui, archer.ID, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.Kind != audit.DayOfLead || e.Subject != "default" || e.Detail != "lead: Elder Able → Elder Archer" {
		t.Errorf("entry %+v", e)
	}
	bishop := byName(t, d, "Elder Bishop")
	if err := admin.SetServiceLead(ctx, d, ui, ss[1].ID, bishop.ID, now); err != nil {
		t.Fatal(err)
	}
	if e := latest(t, d); e.SubjectID != ss[1].ID || e.Subject != "2027-01-03 morning service 2" ||
		e.Detail != "lead: (default) → Elder Bishop" {
		t.Errorf("entry %+v", e)
	}
	if lead, _ := dayof.Lead(ctx, d, ss[1].ID); lead.Name != "Elder Bishop" {
		t.Errorf("lead = %s", lead.Name)
	}
	if err := admin.SetServiceLead(ctx, d, ui, ss[1].ID, 0, now); err != nil {
		t.Fatal(err)
	}
	if lead, _ := dayof.Lead(ctx, d, ss[1].ID); lead.Name != "Elder Archer" {
		t.Errorf("back to default: lead = %s", lead.Name)
	}
	nash := byName(t, d, "Deacon Nash") // inactive in the seed
	if err := admin.SetDefaultLead(ctx, d, ui, nash.ID, now); !errors.Is(err, admin.ErrInactiveLead) {
		t.Errorf("inactive default lead: err = %v", err)
	}
	if err := admin.SetServiceLead(ctx, d, ui, ss[0].ID, nash.ID, now); !errors.Is(err, admin.ErrInactiveLead) {
		t.Errorf("inactive service lead: err = %v", err)
	}
}

// ACC-8, ACC-7: after every kind of change, no audit entry holds an
// email address or a phone number, old or new.
func TestAuditHoldsNoContacts(t *testing.T) {
	d := dbtest.Seeded(t)
	baker := byName(t, d, "Deacon Baker")
	oldEmail := baker.Email
	baker.Email, baker.Mobile = "deacon.baker2@example.org", "(407) 555-0177"
	if _, err := admin.UpdateOfficer(ctx, d, ui, baker, now); err != nil {
		t.Fatal(err)
	}
	baker = byName(t, d, "Deacon Baker")
	baker.Mobile = "407 555 0188"
	if _, err := admin.UpdateOfficer(ctx, d, ui, baker, now); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.CreateOfficer(ctx, d, ui, officer.Officer{Name: "Elder Rook", Office: officer.RE,
		Email: "elder.rook@example.org", Mobile: "4075550199"}, now); err != nil {
		t.Fatal(err)
	}
	s, err := admin.CreateStaff(ctx, d, ui, staff.Staff{Name: "Assistant Vale", Email: "assistant.vale@example.org"}, now)
	if err != nil {
		t.Fatal(err)
	}
	s.Email = "assistant.vale2@example.org"
	if _, err := admin.UpdateStaff(ctx, d, ui, s, now); err != nil {
		t.Fatal(err)
	}
	if err := admin.Grant(ctx, d, ui, person.StaffRef(s.ID), access.Viewer, now); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.DeactivateOfficer(ctx, d, ui, byName(t, d, "Elder Able").ID, now); err != nil {
		t.Fatal(err)
	}

	es := must(audit.List(ctx, d, 100))
	if len(es) < 7 {
		t.Fatalf("only %d entries", len(es))
	}
	for _, e := range es {
		all := strings.Join([]string{e.Actor, e.OnBehalfOf, e.Subject, e.Action, e.Detail}, " ")
		for _, bad := range []string{"@", "555", "+1407", oldEmail} {
			if strings.Contains(all, bad) {
				t.Errorf("entry holds %q: %+v", bad, e)
			}
		}
	}
}

// ACC-9: deactivating someone, or revoking a role, signs him out
// everywhere; reactivating doesn't sign him back in.
func TestRemovalEndsSessions(t *testing.T) {
	d := dbtest.Seeded(t)
	baker := person.OfficerRef(byName(t, d, "Deacon Baker").ID)
	ford, _ := staff.ByName(ctx, d, "Assistant Ford")
	reyes, _ := staff.ByName(ctx, d, "Assistant Reyes")
	start := func(p person.Ref) string {
		raw, _, err := auth.Start(ctx, d, p, now)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	b, f, r := start(baker), start(person.StaffRef(ford.ID)), start(person.StaffRef(reyes.ID))
	if _, err := admin.DeactivateOfficer(ctx, d, ui, baker.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := admin.SetStaffActive(ctx, d, ui, ford.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := admin.Revoke(ctx, d, ui, person.StaffRef(reyes.ID), access.Viewer, now); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{"deactivated officer": b, "deactivated staff": f, "revoked viewer": r} {
		if _, err := auth.Lookup(ctx, d, raw, now); !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("%s still signed in: %v", name, err)
		}
	}
}
