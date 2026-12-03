package access_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

type people struct {
	elder, deacon, avery, quinn person.Ref
}

// fixture: an RE, a deacon, and two staff members; nobody holds a role.
func fixture(t *testing.T) (*sql.DB, people) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.New(t)
	mk := func(o officer.Officer) person.Ref {
		o.Active = true
		o, err := officer.Create(ctx, d, o)
		if err != nil {
			t.Fatal(err)
		}
		return person.OfficerRef(o.ID)
	}
	mkStaff := func(name, email string) person.Ref {
		s, err := staff.Create(ctx, d, staff.Staff{Name: name, Email: email, Active: true})
		if err != nil {
			t.Fatal(err)
		}
		return person.StaffRef(s.ID)
	}
	return d, people{
		elder:  mk(officer.Officer{Name: "Elder Able", Office: officer.RE, Email: "elder.able@example.org"}),
		deacon: mk(officer.Officer{Name: "Deacon Baker", Office: officer.Deacon, Team: "A", Email: "deacon.baker@example.org"}),
		avery:  mkStaff("Admin Avery", "admin.avery@example.org"),
		quinn:  mkStaff("Assistant Quinn", "assistant.quinn@example.org"),
	}
}

func grant(t *testing.T, d *sql.DB, p person.Ref, r access.Role) {
	t.Helper()
	if err := access.Grant(context.Background(), d, p, r, "system"); err != nil {
		t.Fatalf("grant %s to %s: %v", r, p, err)
	}
}

func has(t *testing.T, d *sql.DB, p person.Ref, r access.Role) bool {
	t.Helper()
	ok, err := access.Has(context.Background(), d, p, r)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// ACC-3: roles are data. A second administrator, officer or staff, is a
// grant, and Holders lists the active ones.
func TestGrantAndHolders(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	grant(t, d, p.avery, access.Admin)
	grant(t, d, p.elder, access.Admin)
	grant(t, d, p.elder, access.Admin) // again: no-op
	grant(t, d, p.quinn, access.Viewer)

	if !has(t, d, p.avery, access.Admin) || !has(t, d, p.elder, access.Admin) {
		t.Error("both administrators should hold Admin")
	}
	if has(t, d, p.deacon, access.Admin) || has(t, d, p.quinn, access.Admin) {
		t.Error("non-administrators hold Admin")
	}
	admins, err := access.Holders(ctx, d, access.Admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(admins) != 2 || admins[0].Name != "Admin Avery" || admins[1].Name != "Elder Able" {
		t.Errorf("admins = %+v", admins)
	}
	viewers, err := access.Holders(ctx, d, access.Viewer)
	if err != nil || len(viewers) != 1 || viewers[0].Ref != p.quinn {
		t.Errorf("viewers = %+v, %v", viewers, err)
	}

	// An inactive holder holds nothing and isn't listed.
	if err := access.SetActive(ctx, d, p.elder, false); err != nil {
		t.Fatal(err)
	}
	if has(t, d, p.elder, access.Admin) {
		t.Error("inactive administrator still holds Admin")
	}
	if admins, _ := access.Holders(ctx, d, access.Admin); len(admins) != 1 {
		t.Errorf("after deactivation, admins = %+v", admins)
	}
}

// OFF-9: viewers are staff, never officers, in Go and in the database.
func TestViewerIsStaffOnly(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	if err := access.Grant(ctx, d, p.elder, access.Viewer, "system"); !errors.Is(err, access.ErrViewerNotStaff) {
		t.Errorf("viewer to officer: err = %v", err)
	}
	if _, err := d.ExecContext(ctx,
		`INSERT INTO role_grants (role, officer_id, granted_by) VALUES ('viewer', ?, 'system')`, p.elder.ID); err == nil {
		t.Error("database accepted an officer viewer")
	}
	if _, err := d.ExecContext(ctx,
		`INSERT INTO role_grants (role, officer_id, staff_id, granted_by) VALUES ('admin', ?, ?, 'system')`,
		p.elder.ID, p.avery.ID); err == nil {
		t.Error("database accepted a grant with two holders")
	}
	if err := access.Grant(ctx, d, p.avery, "pastor", "system"); !errors.Is(err, access.ErrUnknownRole) {
		t.Errorf("unknown role: err = %v", err)
	}
	if err := access.Grant(ctx, d, person.StaffRef(999), access.Admin, "system"); !errors.Is(err, person.ErrNotFound) {
		t.Errorf("missing person: err = %v", err)
	}
}

// ACC-3: the last active administrator can't be removed, however it's
// attempted, whether he's an officer or a staff member.
func TestLastAdminProtected(t *testing.T) {
	ctx := context.Background()
	for _, who := range []string{"officer", "staff"} {
		t.Run(who, func(t *testing.T) {
			d, p := fixture(t)
			admin, table := p.elder, "officers"
			if who == "staff" {
				admin, table = p.avery, "staff"
			}
			grant(t, d, admin, access.Admin)

			if err := access.Revoke(ctx, d, admin, access.Admin); !errors.Is(err, access.ErrLastAdmin) {
				t.Errorf("revoke: err = %v, want ErrLastAdmin", err)
			}
			if err := access.SetActive(ctx, d, admin, false); !errors.Is(err, access.ErrLastAdmin) {
				t.Errorf("deactivate: err = %v, want ErrLastAdmin", err)
			}
			if _, err := d.ExecContext(ctx, `DELETE FROM `+table+` WHERE id = ?`, admin.ID); err == nil {
				t.Error("delete: database allowed it")
			}
			if _, err := d.ExecContext(ctx, `DELETE FROM role_grants`); err == nil {
				t.Error("delete all grants: database allowed it")
			}
			if !has(t, d, admin, access.Admin) {
				t.Fatal("administrator lost his role")
			}

			// With a second active administrator, each is allowed.
			other := p.avery
			if who == "staff" {
				other = p.elder
			}
			grant(t, d, other, access.Admin)
			if err := access.Revoke(ctx, d, admin, access.Admin); err != nil {
				t.Errorf("revoke with two admins: %v", err)
			}
			grant(t, d, admin, access.Admin)
			if err := access.SetActive(ctx, d, admin, false); err != nil {
				t.Errorf("deactivate with two admins: %v", err)
			}
			// He's inactive, so the other is now the last.
			if err := access.Revoke(ctx, d, other, access.Admin); !errors.Is(err, access.ErrLastAdmin) {
				t.Errorf("revoke last active: err = %v, want ErrLastAdmin", err)
			}
			// Removing an inactive administrator is fine.
			if _, err := d.ExecContext(ctx, `DELETE FROM `+table+` WHERE id = ?`, admin.ID); err != nil {
				t.Errorf("delete inactive admin: %v", err)
			}
			if !has(t, d, other, access.Admin) {
				t.Error("remaining administrator lost his role")
			}
		})
	}
}

// A database with no administrators yet (before enrollment) is legal,
// and grants are never edited in place.
func TestGrantsAreNotUpdated(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	grant(t, d, p.quinn, access.Viewer)
	if _, err := d.ExecContext(ctx, `UPDATE role_grants SET role = 'admin'`); err == nil {
		t.Error("database allowed a grant to be changed")
	}
	if err := access.Revoke(ctx, d, p.quinn, access.Viewer); err != nil {
		t.Errorf("revoke viewer: %v", err)
	}
	if err := access.Revoke(ctx, d, p.quinn, access.Viewer); !errors.Is(err, access.ErrNoGrant) {
		t.Errorf("revoke twice: err = %v, want ErrNoGrant", err)
	}
}

// ACC-1 (partly): every kind of person against every action defined so
// far. The checks test roles only (ACC-3).
func TestPermissionMatrix(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	grant(t, d, p.avery, access.Admin)
	grant(t, d, p.quinn, access.Viewer)
	inactive, err := officer.Create(ctx, d, officer.Officer{Name: "Deacon Cole", Office: officer.Deacon, Team: "B",
		Email: "deacon.cole@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	nobody, err := staff.Create(ctx, d, staff.Staff{Name: "Staff Reyes", Email: "staff.reyes@example.org", Active: true})
	if err != nil {
		t.Fatal(err)
	}

	who := []struct {
		name string
		ref  person.Ref
	}{
		{"admin (staff)", p.avery},
		{"viewer", p.quinn},
		{"officer", p.elder},
		{"deacon", p.deacon},
		{"inactive officer", person.OfficerRef(inactive.ID)},
		{"staff, no role", person.StaffRef(nobody.ID)},
		{"unknown", person.OfficerRef(999)},
	}
	// Columns follow who.
	want := map[access.Action][]bool{
		access.ViewLineup:     {true, true, true, true, false, false, false},
		access.EditLineup:     {true, false, false, false, false, false, false},
		access.ManagePeople:   {true, false, false, false, false, false, false},
		access.ManageRoles:    {true, false, false, false, false, false, false},
		access.SetDayOfLead:   {true, false, false, false, false, false, false},
		access.SeeContacts:    {true, false, false, false, false, false, false},
		access.ServeCommunion: {false, false, true, true, false, false, false},
		access.SignIn:         {true, true, true, true, false, false, false},
	}
	for action, row := range want {
		for i, w := range who {
			got, err := access.Can(ctx, d, w.ref, action)
			if err != nil {
				t.Fatal(err)
			}
			if got != row[i] {
				t.Errorf("%s may %s = %v, want %v", w.name, action, got, row[i])
			}
		}
	}
}

// ACC-3: Grants lists every grant, inactive holders included.
func TestGrants(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	gs, err := access.Grants(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range gs {
		got = append(got, string(g.Role)+" "+g.Holder.Name)
	}
	want := "admin Admin Avery, packet Fallback Mailbox, viewer Assistant Ford, viewer Assistant Reyes"
	if strings.Join(got, ", ") != want {
		t.Errorf("Grants = %v, want %s", got, want)
	}
}

// ACC-2, EVE-12: a deacon sees morning services, and an evening service
// only while he holds a position in it; officers, viewers and
// administrators see both.
func TestSeesService(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	grant(t, d, p.avery, access.Admin)
	grant(t, d, p.quinn, access.Viewer)
	svc := func(format string, no int) int64 {
		res, err := d.Exec(`INSERT INTO services (date, start_time, format, service_no, deacon_team) VALUES ('2027-01-17', '09:30', ?, ?, 'A')`, format, no)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	morning, eveningSvc := svc("morning", 1), svc("evening", 1)
	sees := func(r person.Ref, id int64) bool {
		ok, err := access.SeesService(ctx, d, r, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, r := range []person.Ref{p.avery, p.quinn, p.elder} {
		if !sees(r, morning) || !sees(r, eveningSvc) {
			t.Errorf("%s doesn't see both", r)
		}
	}
	if !sees(p.deacon, morning) || sees(p.deacon, eveningSvc) {
		t.Error("deacon: wants morning only")
	}
	var pos int64
	d.QueryRow(`SELECT id FROM positions WHERE code = 'WT'`).Scan(&pos)
	if _, err := d.Exec(`INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by) VALUES (?, ?, ?, 'assigned', 'admin-ui')`,
		eveningSvc, pos, p.deacon.ID); err != nil {
		t.Fatal(err)
	}
	if !sees(p.deacon, eveningSvc) {
		t.Error("deacon placed in the evening doesn't see it")
	}
	if _, err := d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL`); err != nil {
		t.Fatal(err)
	}
	if sees(p.deacon, eveningSvc) || sees(person.StaffRef(999), morning) {
		t.Error("released deacon, or unknown person, sees it")
	}
	// ACC-2 [S7]: the evening service's day-of lead sees it, a deacon too.
	if _, err := d.Exec(`UPDATE services SET day_of_lead_id = ? WHERE id = ?`, p.deacon.ID, eveningSvc); err != nil {
		t.Fatal(err)
	}
	if !sees(p.deacon, eveningSvc) {
		t.Error("deacon leading the evening service doesn't see it")
	}
	if _, err := d.Exec(`UPDATE services SET day_of_lead_id = NULL`); err != nil {
		t.Fatal(err)
	}
	if sees(p.deacon, eveningSvc) {
		t.Error("deacon no longer leading still sees it")
	}
}

// NFR-13: the packet role goes to a staff record only, allows nothing in
// Lineup, and its holders are listed for the packet to be sent to.
func TestPacketRole(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	if err := access.Grant(ctx, d, p.elder, access.Packet, "system"); !errors.Is(err, access.ErrPacketNotStaff) {
		t.Errorf("officer granted packet: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO role_grants (role, officer_id, granted_by) VALUES ('packet', ?, 'x')`, p.elder.ID); err == nil {
		t.Error("the database let an officer hold packet")
	}
	grant(t, d, p.quinn, access.Packet)
	if !has(t, d, p.quinn, access.Packet) {
		t.Error("staff not granted packet")
	}
	for _, a := range []access.Action{access.ViewLineup, access.EditLineup, access.SeeContacts, access.ServeCommunion, access.SignIn} {
		if ok, _ := access.Can(ctx, d, p.quinn, a); ok {
			t.Errorf("packet holder may %s", a)
		}
	}
	hs, err := access.Holders(ctx, d, access.Packet)
	if err != nil || len(hs) != 1 || hs[0].Ref != p.quinn {
		t.Errorf("holders: %v %v", hs, err)
	}
	if err := access.Revoke(ctx, d, p.quinn, access.Packet); err != nil {
		t.Fatal(err)
	}
}

// ACC-3: the last-administrator rules survive the rebuild of role_grants
// for the packet role (migration 0028), and foreign keys still hold.
func TestLastAdminAfterPacketMigration(t *testing.T) {
	ctx := context.Background()
	d, p := fixture(t)
	grant(t, d, p.avery, access.Admin)
	if err := access.Revoke(ctx, d, p.avery, access.Admin); !errors.Is(err, access.ErrLastAdmin) {
		t.Errorf("revoke last admin: %v", err)
	}
	if err := access.SetActive(ctx, d, p.avery, false); !errors.Is(err, access.ErrLastAdmin) {
		t.Errorf("deactivate last admin: %v", err)
	}
	if _, err := d.Exec(`DELETE FROM staff WHERE id = ?`, p.avery.ID); err == nil || !strings.Contains(err.Error(), "last administrator") {
		t.Errorf("delete last admin: %v", err)
	}
	if _, err := d.Exec(`UPDATE role_grants SET role = 'viewer'`); err == nil {
		t.Error("a grant was edited")
	}
	rows, err := d.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign key check failed")
	}
}
