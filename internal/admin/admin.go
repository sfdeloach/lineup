// Package admin makes the administrator's changes to people, roles and
// day-of leads (OFF-1, OFF-3, ACC-3, DAY-1). Each change runs in one
// transaction with its audit entry (ACC-8), so a change is logged if and
// only if it is made. The admin screens call it; so can the command line.
//
// Who acts is an Actor: the signed-in administrator on the screens
// (staff:N or officer:N), or cli on the command line.
package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

// UI is the actor recorded for changes made from the admin screens
// before sign-in existed (Stage 6), when they were reachable only from
// the server itself. Older audit entries and lineup history carry it.
const UI = "admin-ui"

// Actor is who makes a change, and for whom when not himself.
type Actor struct {
	By         string // officer:N, staff:N, admin-ui or cli
	OnBehalfOf string
}

func (a Actor) record(ctx context.Context, tx *sql.Tx, kind string, id int64, subject, action, detail string, now time.Time) error {
	return audit.Record(ctx, tx, audit.Entry{At: now, Actor: a.By, OnBehalfOf: a.OnBehalfOf,
		Kind: kind, SubjectID: id, Subject: subject, Action: action, Detail: detail})
}

// inTx runs fn in a write transaction and commits it if fn succeeds.
func inTx(ctx context.Context, d *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func officerFields(o officer.Officer) []audit.Field {
	return []audit.Field{
		{Name: "name", New: o.Name},
		{Name: "office", New: string(o.Office)},
		{Name: "team", New: o.Team},
		{Name: "email", New: o.Email, Contact: true},
		{Name: "mobile", New: o.Mobile, Contact: true},
	}
}

// CreateOfficer adds an active officer (OFF-1). Problems with his fields
// are a *check.Error.
func CreateOfficer(ctx context.Context, d *sql.DB, a Actor, o officer.Officer, now time.Time) (officer.Officer, error) {
	o.Active = true
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if o, err = officer.Create(ctx, tx, o); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Officer, o.ID, o.Name, "create", audit.Diff(officerFields(o)...), now)
	})
	return o, err
}

// UpdateOfficer stores an officer's edited name, office, team, email and
// mobile (OFF-1). His office and team can't change while he is on a base
// roster, holds a position in an upcoming service, or stands by for one,
// so an edit can't break OFF-4 or OFF-5; that is refused as a problem
// with the office or team field.
func UpdateOfficer(ctx context.Context, d *sql.DB, a Actor, o officer.Officer, now time.Time) (officer.Officer, error) {
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		old, err := officer.Get(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		if old.Office != o.Office || old.Team != o.Team {
			if msg, err := committed(ctx, tx, old, now); err != nil {
				return err
			} else if msg != "" {
				p := check.Problems{}
				if old.Office != o.Office {
					p.Add("office", msg+" before changing his office.")
				} else {
					p.Add("team", msg+" before changing his team.")
				}
				return p.Err()
			}
		}
		if o, err = officer.Update(ctx, tx, o); err != nil {
			return err
		}
		fs := officerFields(o)
		for i, v := range []string{old.Name, string(old.Office), old.Team, old.Email, old.Mobile} {
			fs[i].Old = v
		}
		if diff := audit.Diff(fs...); diff != "" {
			return a.record(ctx, tx, audit.Officer, o.ID, o.Name, "update", diff, now)
		}
		return nil
	})
	return o, err
}

// committed says what ties an officer to his office and team, or "" if
// nothing does.
func committed(ctx context.Context, tx *sql.Tx, o officer.Officer, now time.Time) (string, error) {
	today := now.In(lineup.Zone).Format(lineup.DateLayout)
	var roster, serving, standing int
	err := tx.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM base_roster_slots WHERE officer_id = ?1)
		     + (SELECT count(*) FROM re_home_positions WHERE officer_id = ?1),
		       (SELECT count(*) FROM assignments a JOIN services s ON s.id = a.service_id
		        WHERE a.officer_id = ?1 AND a.state IN ('assigned', 'confirmed')
		          AND s.status <> 'cancelled' AND s.date >= ?2),
		       (SELECT count(*) FROM standby b JOIN services s ON s.id = b.service_id
		        WHERE b.officer_id = ?1 AND s.status <> 'cancelled' AND s.date >= ?2)`,
		o.ID, today).Scan(&roster, &serving, &standing)
	if err != nil {
		return "", err
	}
	var what []string
	if roster > 0 {
		what = append(what, "off the base rosters")
	}
	if serving > 0 {
		what = append(what, fmt.Sprintf("out of his %d upcoming %s", serving, plural(serving, "position", "positions")))
	}
	if standing > 0 {
		what = append(what, "off standby")
	}
	if len(what) == 0 {
		return "", nil
	}
	msg := "Take him " + what[0]
	for i, w := range what[1:] {
		if i == len(what)-2 {
			msg += " and " + w
		} else {
			msg += ", " + w
		}
	}
	return msg, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// DeactivateOfficer deactivates an officer in one action (OFF-3; see
// flow.DeactivateOfficer). The last active administrator is refused
// with access.ErrLastAdmin, and nothing changes.
func DeactivateOfficer(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) (flow.Deactivation, error) {
	var dz flow.Deactivation
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if dz, err = flow.DeactivateOfficer(ctx, tx, id, a.By, now); err != nil {
			return err
		}
		if _, err := auth.EndAll(ctx, tx, person.OfficerRef(id)); err != nil { // ACC-9
			return err
		}
		detail := fmt.Sprintf("active: yes → no; %d %s opened, %d standby %s left, %d %s revoked",
			len(dz.Released), plural(len(dz.Released), "position", "positions"),
			len(dz.Standby), plural(len(dz.Standby), "list", "lists"),
			dz.Links, plural(int(dz.Links), "link", "links"))
		if dz.Default {
			detail += "; no longer the default day-of lead"
		}
		return a.record(ctx, tx, audit.Officer, id, dz.Officer.Name, "deactivate", detail, now)
	})
	return dz, err
}

// ReactivateOfficer makes an inactive officer active again; nothing
// deactivating him did is restored.
func ReactivateOfficer(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		o, err := officer.Get(ctx, tx, id)
		if err != nil || o.Active {
			return err
		}
		if err := flow.ReactivateOfficer(ctx, tx, id); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Officer, id, o.Name, "reactivate", "active: no → yes", now)
	})
}

// ResumeOfficerEmail lets email go to an officer again after a bounce or
// a spam complaint stopped it (NOT-9), such as once he has fixed his
// mailbox. It does nothing if email isn't stopped.
func ResumeOfficerEmail(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		o, err := officer.Get(ctx, tx, id)
		if err != nil || o.EmailStopped == "" {
			return err
		}
		if _, err := officer.ResumeEmail(ctx, tx, id); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Officer, id, o.Name, "resume email", "stopped after a "+o.EmailStopped, now)
	})
}

// ResumeStaffEmail is ResumeOfficerEmail for a staff member.
func ResumeStaffEmail(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		x, err := staff.Get(ctx, tx, id)
		if err != nil || x.EmailStopped == "" {
			return err
		}
		if _, err := staff.ResumeEmail(ctx, tx, id); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Staff, id, x.Name, "resume email", "stopped after a "+x.EmailStopped, now)
	})
}

// CreateStaff adds an active staff member (OFF-1).
func CreateStaff(ctx context.Context, d *sql.DB, a Actor, s staff.Staff, now time.Time) (staff.Staff, error) {
	s.Active = true
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if s, err = staff.Create(ctx, tx, s); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Staff, s.ID, s.Name, "create",
			audit.Diff(audit.Field{Name: "name", New: s.Name}, audit.Field{Name: "email", New: s.Email, Contact: true}), now)
	})
	return s, err
}

// UpdateStaff stores a staff member's edited name and email (OFF-1).
func UpdateStaff(ctx context.Context, d *sql.DB, a Actor, s staff.Staff, now time.Time) (staff.Staff, error) {
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		old, err := staff.Get(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		if s, err = staff.Update(ctx, tx, s); err != nil {
			return err
		}
		diff := audit.Diff(audit.Field{Name: "name", Old: old.Name, New: s.Name},
			audit.Field{Name: "email", Old: old.Email, New: s.Email, Contact: true})
		if diff == "" {
			return nil
		}
		return a.record(ctx, tx, audit.Staff, s.ID, s.Name, "update", diff, now)
	})
	return s, err
}

// SetStaffActive activates or deactivates a staff member. An inactive
// staff member holds no roles and receives nothing. The last active
// administrator is refused with access.ErrLastAdmin (ACC-3).
func SetStaffActive(ctx context.Context, d *sql.DB, a Actor, id int64, active bool, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		s, err := staff.Get(ctx, tx, id)
		if err != nil || s.Active == active {
			return err
		}
		if err := access.SetActive(ctx, tx, person.StaffRef(id), active); err != nil {
			return err
		}
		if !active {
			if _, err := auth.EndAll(ctx, tx, person.StaffRef(id)); err != nil { // ACC-9
				return err
			}
		}
		action, detail := "deactivate", "active: yes → no"
		if active {
			action, detail = "reactivate", "active: no → yes"
		}
		return a.record(ctx, tx, audit.Staff, id, s.Name, action, detail, now)
	})
}

// Grant gives a role to a person (ACC-3). Viewer goes to staff only
// (access.ErrViewerNotStaff, OFF-9). Granting a role he holds does
// nothing.
func Grant(ctx context.Context, d *sql.DB, a Actor, p person.Ref, role access.Role, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		who, err := person.Lookup(ctx, tx, p)
		if err != nil {
			return err
		}
		if has, err := granted(ctx, tx, p, role); err != nil || has {
			return err
		}
		if err := access.Grant(ctx, tx, p, role, a.By); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Role, p.ID, who.Name, "grant "+string(role), p.String(), now)
	})
}

// Revoke takes a role away. The last active administrator is refused
// with access.ErrLastAdmin (ACC-3). The person is signed out everywhere,
// so a revoked administrator's open pages stop working at once (ACC-9).
func Revoke(ctx context.Context, d *sql.DB, a Actor, p person.Ref, role access.Role, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		who, err := person.Lookup(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := access.Revoke(ctx, tx, p, role); err != nil {
			return err
		}
		if _, err := auth.EndAll(ctx, tx, p); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Role, p.ID, who.Name, "revoke "+string(role), p.String(), now)
	})
}

// granted reports whether a person holds a grant, active or not.
func granted(ctx context.Context, tx *sql.Tx, p person.Ref, role access.Role) (bool, error) {
	col := "staff_id"
	if p.Kind == person.Officer {
		col = "officer_id"
	}
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM role_grants WHERE role = ? AND `+col+` = ?`,
		string(role), p.ID).Scan(&n)
	return n > 0, err
}

// ErrInactiveLead is returned when choosing an inactive officer as a
// day-of lead (DAY-1).
var ErrInactiveLead = errors.New("admin: the day-of lead must be an active officer")

// SetDefaultLead makes an active officer the default day-of lead (DAY-1).
func SetDefaultLead(ctx context.Context, d *sql.DB, a Actor, officerID int64, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		to, err := activeOfficer(ctx, tx, officerID)
		if err != nil {
			return err
		}
		oldID, err := dayof.Default(ctx, tx)
		if err != nil || oldID == officerID {
			return err
		}
		if err := dayof.SetDefault(ctx, tx, officerID); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.DayOfLead, 0, "default", "set",
			audit.Diff(audit.Field{Name: "lead", Old: nameOf(ctx, tx, oldID), New: to.Name}), now)
	})
}

// SetServiceLead gives one service its own day-of lead (DAY-1), or with
// officerID 0 returns it to the default.
func SetServiceLead(ctx context.Context, d *sql.DB, a Actor, serviceID, officerID int64, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		s, err := lineup.GetService(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		oldID, err := dayof.Own(ctx, tx, serviceID)
		if err != nil || oldID == officerID {
			return err
		}
		newName := "(default)"
		if officerID == 0 {
			err = dayof.ClearForService(ctx, tx, serviceID)
		} else {
			var to officer.Officer
			if to, err = activeOfficer(ctx, tx, officerID); err != nil {
				return err
			}
			newName = to.Name
			err = dayof.SetForService(ctx, tx, serviceID, officerID)
		}
		if err != nil {
			return err
		}
		oldName := "(default)"
		if oldID != 0 {
			oldName = nameOf(ctx, tx, oldID)
		}
		subject := fmt.Sprintf("%s %s service %d", s.Date, s.Format, s.ServiceNo)
		return a.record(ctx, tx, audit.DayOfLead, serviceID, subject, "set",
			audit.Diff(audit.Field{Name: "lead", Old: oldName, New: newName}), now)
	})
}

func activeOfficer(ctx context.Context, tx *sql.Tx, id int64) (officer.Officer, error) {
	o, err := officer.Get(ctx, tx, id)
	if err != nil {
		return o, err
	}
	if !o.Active {
		return o, ErrInactiveLead
	}
	return o, nil
}

func nameOf(ctx context.Context, tx *sql.Tx, officerID int64) string {
	if officerID == 0 {
		return ""
	}
	o, err := officer.Get(ctx, tx, officerID)
	if err != nil {
		return fmt.Sprintf("officer %d", officerID)
	}
	return o.Name
}

// ResetTOTP removes a person's authenticator app and recovery codes and
// signs him out everywhere (ACC-6), for a lost phone. Another
// administrator does it from the Roles screen; for the last
// administrator, it is done on the server (lineup totp reset, NFR-5).
// It reports whether he had an app to remove; the audit log records it.
func ResetTOTP(ctx context.Context, d *sql.DB, a Actor, p person.Ref, now time.Time) (bool, error) {
	var had bool
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		if _, err := person.Lookup(ctx, tx, p); err != nil {
			return err
		}
		var err error
		had, err = auth.Reset(ctx, tx, a.By, p, now)
		return err
	})
	return had, err
}
