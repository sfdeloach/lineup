package access

import (
	"context"
	"slices"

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
