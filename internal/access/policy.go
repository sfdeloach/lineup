package access

import (
	"context"
	"slices"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/person"
)

// Action is something a person may be allowed to do (ACC-1). Actions
// specific to one service or position (confirming your own position,
// acting as that service's day-of lead) are checked where they happen.
type Action string

const (
	ViewLineup     Action = "view-lineup"     // SPEC §4: officers, viewers, administrators
	EditLineup     Action = "edit-lineup"     // GEN-6, administrator override
	ManagePeople   Action = "manage-people"   // OFF-1: officers and staff
	ManageRoles    Action = "manage-roles"    // ACC-3
	SetDayOfLead   Action = "set-day-of-lead" // DAY-1
	SeeContacts    Action = "see-contacts"    // ACC-7: phone numbers and emails
	ServeCommunion Action = "serve"           // OFF-2, OFF-9: be assigned, claim, stand by
	SignIn         Action = "sign-in"         // ACC-4: never the packet mailbox (NFR-13)
)

// policy lists the roles allowed each action. It names roles only,
// never people (ACC-3).
var policy = map[Action][]Role{
	ViewLineup:     {Admin, Viewer, Officer},
	EditLineup:     {Admin},
	ManagePeople:   {Admin},
	ManageRoles:    {Admin},
	SetDayOfLead:   {Admin},
	SeeContacts:    {Admin},
	ServeCommunion: {Officer},
	SignIn:         {Admin, Viewer, Officer},
}

// Allowed reports whether any of roles may take an action.
func Allowed(roles []Role, a Action) bool {
	for _, want := range policy[a] {
		if slices.Contains(roles, want) {
			return true
		}
	}
	return false
}

// Can reports whether a person may take an action now.
func Can(ctx context.Context, q person.Querier, p person.Ref, a Action) (bool, error) {
	roles, err := Roles(ctx, q, p)
	if err != nil {
		return false, err
	}
	return Allowed(roles, a), nil
}

// SeesService reports whether a person may see one service's lineup
// (ACC-2, EVE-12): anyone who may view lineups, except that a deacon
// sees an evening service only while he holds a position in it, placed
// there by the administrator, or while he is its day-of lead. My page lists only positions he holds,
// which this allows; the lineup pages for officers (later in Stage 7)
// use it.
func SeesService(ctx context.Context, q person.Querier, p person.Ref, serviceID int64) (bool, error) {
	roles, err := Roles(ctx, q, p)
	if err != nil || !Allowed(roles, ViewLineup) {
		return false, err
	}
	if slices.Contains(roles, Admin) || slices.Contains(roles, Viewer) || p.Kind != person.Officer {
		return true, nil
	}
	var format, office string
	if err := q.QueryRowContext(ctx, `SELECT format FROM services WHERE id = ?`, serviceID).Scan(&format); err != nil {
		return false, err
	}
	if err := q.QueryRowContext(ctx, `SELECT office FROM officers WHERE id = ?`, p.ID).Scan(&office); err != nil {
		return false, err
	}
	if format != "evening" || office != "DEACON" {
		return true, nil
	}
	// The service's day-of lead sees it, a deacon leading an evening
	// service too (ACC-2 [S7]).
	if lead, err := dayof.Leads(ctx, q, p, serviceID); err != nil || lead {
		return lead, err
	}
	var n int
	err = q.QueryRowContext(ctx, `SELECT count(*) FROM assignments
		WHERE service_id = ? AND officer_id = ? AND state IN ('assigned', 'confirmed')`, serviceID, p.ID).Scan(&n)
	return n > 0, err
}
