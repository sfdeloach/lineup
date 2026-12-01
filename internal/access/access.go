// Package access holds roles as data and the permission checks built on
// them (ACC-1, ACC-3). Checks ask what roles a person holds, never who
// he is, so a second administrator needs a grant, not a code change.
package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

// Role is a role a person can hold.
type Role string

const (
	// Admin is granted (ACC-3): an officer or a staff member.
	Admin Role = "admin"
	// Viewer is granted to staff only (OFF-9): read-only lineup.
	Viewer Role = "viewer"
	// Packet is granted to staff only: the restricted mailbox that
	// receives the fallback packet (NFR-13). It allows no action in
	// Lineup; it only says where the packet goes.
	Packet Role = "packet"
	// Officer is not granted: every active officer holds it.
	Officer Role = "officer"
)

// Granted reports whether a role is held by grant rather than derived.
func (r Role) Granted() bool { return r == Admin || r == Viewer || r == Packet }

var (
	// ErrLastAdmin is returned when a change would leave no active
	// administrator (ACC-3).
	ErrLastAdmin = errors.New("access: the last administrator can't be removed")
	// ErrViewerNotStaff is returned when granting viewer to an officer (OFF-9).
	ErrViewerNotStaff = errors.New("access: only staff can be viewers")
	// ErrPacketNotStaff is returned when granting packet to an officer:
	// the packet's mailbox is a staff record (NFR-13).
	ErrPacketNotStaff = errors.New("access: only a staff record can be the packet mailbox")
	// ErrUnknownRole is returned for a role that can't be granted.
	ErrUnknownRole = errors.New("access: unknown role")
	// ErrNoGrant is returned when revoking a role the person doesn't hold.
	ErrNoGrant = errors.New("access: no such grant")
)

// lastAdmin maps the database's refusal to ErrLastAdmin.
func lastAdmin(err error) error {
	if err != nil && strings.Contains(err.Error(), "last administrator") {
		return fmt.Errorf("%w (%v)", ErrLastAdmin, err)
	}
	return err
}

func holderCol(p person.Ref) string {
	if p.Kind == person.Officer {
		return "officer_id"
	}
	return "staff_id"
}

// Grant gives a role to a person. by is the actor making the grant.
// Granting a role he already holds does nothing.
func Grant(ctx context.Context, q person.Querier, p person.Ref, role Role, by string) error {
	if !role.Granted() {
		return fmt.Errorf("%w: %q", ErrUnknownRole, role)
	}
	if role == Viewer && p.Kind != person.Staff {
		return ErrViewerNotStaff
	}
	if role == Packet && p.Kind != person.Staff {
		return ErrPacketNotStaff
	}
	if _, err := person.Lookup(ctx, q, p); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO role_grants (role, `+holderCol(p)+`, granted_by) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, string(role), p.ID, by)
	return err
}

// Revoke takes a role away. The database refuses to remove the last
// active administrator (ErrLastAdmin).
func Revoke(ctx context.Context, q person.Querier, p person.Ref, role Role) error {
	if !p.Valid() {
		return person.ErrBadRef
	}
	res, err := q.ExecContext(ctx,
		`DELETE FROM role_grants WHERE role = ? AND `+holderCol(p)+` = ?`, string(role), p.ID)
	if err != nil {
		return lastAdmin(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoGrant
	}
	return nil
}

// SetActive activates or deactivates an officer or staff member,
// reporting ErrLastAdmin when the database refuses to deactivate the
// last active administrator.
func SetActive(ctx context.Context, q person.Querier, p person.Ref, active bool) error {
	var err error
	switch p.Kind {
	case person.Officer:
		err = officer.SetActive(ctx, q, p.ID, active)
	case person.Staff:
		err = staff.SetActive(ctx, q, p.ID, active)
	default:
		return person.ErrBadRef
	}
	return lastAdmin(err)
}

// Roles returns the roles a person holds now: his grants and, for an
// officer, Officer. An inactive person holds none.
func Roles(ctx context.Context, q person.Querier, p person.Ref) ([]Role, error) {
	who, err := person.Lookup(ctx, q, p)
	if errors.Is(err, person.ErrNotFound) {
		return nil, nil
	}
	if err != nil || !who.Active {
		return nil, err
	}
	var roles []Role
	if p.Kind == person.Officer {
		roles = append(roles, Officer)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT role FROM role_grants WHERE `+holderCol(p)+` = ? ORDER BY role`, p.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		roles = append(roles, Role(r))
	}
	return roles, rows.Err()
}

// Has reports whether a person holds a role now. Inactive people hold no
// roles.
func Has(ctx context.Context, q person.Querier, p person.Ref, role Role) (bool, error) {
	roles, err := Roles(ctx, q, p)
	return err == nil && slices.Contains(roles, role), err
}

// Holders returns the active people holding a granted role, by name:
// for example, the administrators to alert.
func Holders(ctx context.Context, q person.Querier, role Role) ([]person.Person, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT coalesce(officer_id, 0), coalesce(staff_id, 0) FROM role_grants WHERE role = ?`, string(role))
	if err != nil {
		return nil, err
	}
	var refs []person.Ref
	for rows.Next() {
		var o, s int64
		if err := rows.Scan(&o, &s); err != nil {
			rows.Close()
			return nil, err
		}
		if o != 0 {
			refs = append(refs, person.OfficerRef(o))
		} else {
			refs = append(refs, person.StaffRef(s))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var ps []person.Person
	for _, r := range refs {
		p, err := person.Lookup(ctx, q, r)
		if err != nil {
			return nil, err
		}
		if p.Active {
			ps = append(ps, p)
		}
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
	return ps, nil
}

// GrantRow is one role grant and its holder, active or not.
type GrantRow struct {
	Role      Role
	Holder    person.Person
	GrantedAt string
	GrantedBy string
}

// Grants lists every grant of the granted roles, by role then holder's
// name. A grant held by an inactive person gives no access (Roles) but
// is listed, so the administrator can see and revoke it.
func Grants(ctx context.Context, q person.Querier) ([]GrantRow, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT role, coalesce(officer_id, 0), coalesce(staff_id, 0), granted_at, granted_by FROM role_grants`)
	if err != nil {
		return nil, err
	}
	type raw struct {
		role, at, by string
		ref          person.Ref
	}
	var rs []raw
	for rows.Next() {
		var x raw
		var o, s int64
		if err := rows.Scan(&x.role, &o, &s, &x.at, &x.by); err != nil {
			rows.Close()
			return nil, err
		}
		x.ref = person.StaffRef(s)
		if o != 0 {
			x.ref = person.OfficerRef(o)
		}
		rs = append(rs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []GrantRow
	for _, x := range rs {
		p, err := person.Lookup(ctx, q, x.ref)
		if err != nil {
			return nil, err
		}
		out = append(out, GrantRow{Role: Role(x.role), Holder: p, GrantedAt: x.at, GrantedBy: x.by})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		return out[i].Holder.Name < out[j].Holder.Name
	})
	return out, nil
}
