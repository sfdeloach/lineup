package admin_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/sheet"
	"github.com/sfdeloach/lineup/internal/staff"
)

var cli = admin.Actor{By: "cli"}

func importRows() []sheet.Row {
	return []sheet.Row{
		{Line: 2, Officer: officer.Officer{Name: "Elder Young", Office: officer.RE, Active: true, Email: "elder.young@example.org", Mobile: "+14075550101"}},
		{Line: 3, Officer: officer.Officer{Name: "Elder Able", Office: officer.RE, Active: true, Email: "elder.able@example.org"}},
		{Line: 4, Officer: officer.Officer{Name: "Deacon Baker", Office: officer.Deacon, Team: "A", Active: false, Email: "deacon.baker@example.org"}},
	}
}

func counts(t *testing.T, d *sql.DB) (officers, entries int) {
	t.Helper()
	if err := d.QueryRow(`SELECT (SELECT count(*) FROM officers), (SELECT count(*) FROM audit_log)`).Scan(&officers, &entries); err != nil {
		t.Fatal(err)
	}
	return
}

// OFF-10, ACC-8: a check changes nothing; the load stores everyone and
// logs each without contact details; a second load is refused.
func TestImportOfficers(t *testing.T) {
	d := dbtest.New(t)
	if ps, err := admin.ImportOfficers(ctx, d, cli, importRows(), true, now); err != nil || len(ps) > 0 {
		t.Fatalf("check: %v %v", ps, err)
	}
	if o, e := counts(t, d); o != 0 || e != 0 {
		t.Fatalf("the check stored %d officers, %d entries", o, e)
	}
	if ps, err := admin.ImportOfficers(ctx, d, cli, importRows(), false, now); err != nil || len(ps) > 0 {
		t.Fatalf("load: %v %v", ps, err)
	}
	if o := byName(t, d, "Elder Young"); !o.Active || o.Mobile != "+14075550101" {
		t.Errorf("%+v", o)
	}
	if o := byName(t, d, "Deacon Baker"); o.Active || o.Team != "A" {
		t.Errorf("%+v", o)
	}
	es, err := audit.List(ctx, d, 10)
	if err != nil || len(es) != 3 {
		t.Fatalf("%d entries, %v", len(es), err)
	}
	for _, e := range es {
		if e.Actor != "cli" || e.Kind != audit.Officer || e.Action != "import" || e.SubjectID == 0 ||
			!strings.Contains(e.Detail, "email added") || strings.Contains(e.Detail, "@") || strings.Contains(e.Detail, "555") {
			t.Errorf("entry %+v", e)
		}
	}
	// The rotation starts in the file's order, not by name.
	order, err := rotation.Order(ctx, d)
	if err != nil || len(order) != 2 || order[0].Name != "Elder Young" {
		t.Errorf("rotation %+v %v", order, err)
	}
	for _, checkOnly := range []bool{true, false} {
		if _, err := admin.ImportOfficers(ctx, d, cli, importRows(), checkOnly, now); !errors.Is(err, admin.ErrHasOfficers) {
			t.Errorf("again (check %v): %v", checkOnly, err)
		}
	}
	if o, e := counts(t, d); o != 3 || e != 3 {
		t.Errorf("after a refused load: %d officers, %d entries", o, e)
	}
}

// One bad row loads nobody, and every clash is reported by line.
func TestImportAllOrNothing(t *testing.T) {
	d := dbtest.New(t)
	if _, err := staff.Create(ctx, d, staff.Staff{Name: "elder able", Email: "DEACON.BAKER@example.org", Active: true}); err != nil {
		t.Fatal(err)
	}
	rows := append(importRows(), sheet.Row{Line: 9, Officer: officer.Officer{Name: "Elder Zane", Office: officer.RE, Active: true, Email: "elder.young@example.org"}})
	ps, err := admin.ImportOfficers(ctx, d, cli, rows, false, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range ps {
		got = append(got, p.String())
	}
	want := "line 3, Name: A staff member has the same name.|line 4, Email: A staff member uses this address.|" +
		"line 9, Email: Someone else already uses this email address."
	if strings.Join(got, "|") != want {
		t.Errorf("got %q", got)
	}
	if o, e := counts(t, d); o != 0 || e != 0 {
		t.Errorf("stored %d officers, %d entries", o, e)
	}
}

// A row only the database refuses is reported without his name.
func TestImportDatabaseRefusal(t *testing.T) {
	d := dbtest.New(t)
	if _, err := d.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON officers BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := admin.ImportOfficers(ctx, d, cli, importRows(), false, now)
	if err == nil || !strings.Contains(err.Error(), "line 2 couldn't be stored") || strings.Contains(err.Error(), "Young") {
		t.Errorf("err = %v", err)
	}
}

// ACC-3: the first administrator, all or nothing, logged by reference.
func TestAddAdmin(t *testing.T) {
	d := dbtest.New(t)
	s, err := admin.AddAdmin(ctx, d, cli, staff.Staff{Name: "Admin Avery", Email: "admin.avery@example.org"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := access.Has(ctx, d, person.StaffRef(s.ID), access.Admin); err != nil || !ok {
		t.Errorf("not an administrator: %v", err)
	}
	if e := latest(t, d); e.Action != "grant admin" || e.Actor != "cli" || strings.Contains(e.Detail, "@") {
		t.Errorf("entry %+v", e)
	}
	if _, err := admin.AddAdmin(ctx, d, cli, staff.Staff{Name: "Admin Two", Email: "ADMIN.AVERY@example.org"}, now); problems(t, err)["email"] == "" {
		t.Errorf("taken address: %v", err)
	}
	// If the grant fails, nobody is added.
	if _, err := d.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON role_grants BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.AddAdmin(ctx, d, cli, staff.Staff{Name: "Admin Three", Email: "admin.three@example.org"}, now); err == nil {
		t.Error("want an error")
	}
	if _, err := staff.ByName(ctx, d, "Admin Three"); !errors.Is(err, staff.ErrNotFound) {
		t.Errorf("left behind: %v", err)
	}
}
