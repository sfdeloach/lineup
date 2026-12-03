package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

var (
	// ErrNotOpen is returned for a change from the day-of view outside
	// its window: before the deadline, or after the service day (DAY-3).
	ErrNotOpen = errors.New("flow: the day-of view isn't open for this service")
	// ErrNoChange is returned when the change asked for is already so.
	ErrNoChange = errors.New("flow: nothing to change")
)

// LeadMove is a change from the day-of view (DAY-3, STB-7): the day-of
// lead, or an administrator, puts officerID in a position, open or
// replacing its holder, or leaves it empty (officerID 0). No swaps: a man
// already serving in the service is refused (lineup.ErrAlreadyServing).
// It is allowed from the deadline until the end of the service day.
//
// Before the service day it is an administrator's override (Place or
// Remove): the men affected are emailed, and the lead isn't told of his
// own change. On the service day nobody is emailed, since he tells them
// in person; it is allowed after the service starts, and a man put in is
// placed confirmed and checked in. Every change is in the position's
// history with the actor (REC-1).
func LeadMove(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string, now time.Time) (Override, error) {
	var ov Override
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return ov, err
	}
	if ov.Service, err = lineup.GetService(ctx, tx, a.ServiceID); err != nil {
		return ov, err
	}
	ov.Position = fmt.Sprintf("%s (%s)", a.Position.Name(), a.Position.Code)
	phase, _, err := dayof.Window(ctx, tx, ov.Service, now)
	if err != nil {
		return ov, err
	}
	if phase != dayof.Open && phase != dayof.Day {
		return ov, ErrNotOpen
	}
	held := a.State == lineup.Assigned || a.State == lineup.Confirmed
	if (officerID == 0 && !held) || (officerID != 0 && officerID == a.OfficerID) {
		return ov, ErrNoChange
	}
	if officerID != 0 && ov.Service.Format == "evening" {
		// Deacons serve in the evening only by the administrator's own
		// override (EVE-12, ACC-2).
		o, err := officer.Get(ctx, tx, officerID)
		if err != nil {
			return ov, err
		}
		if o.Office != officer.RE {
			return ov, lineup.ErrNotEligible
		}
	}
	if phase == dayof.Open {
		if held {
			return Remove(ctx, tx, assignmentID, officerID, actor, now)
		}
		return Place(ctx, tx, assignmentID, officerID, actor, now)
	}

	// The service day.
	ov.Day, ov.Late = true, true
	if held {
		was, err := lineup.Remove(ctx, tx, assignmentID, actor)
		if err != nil {
			return ov, err
		}
		if err := token.RevokeAssignment(ctx, tx, was.ID, was.OfficerID, now); err != nil {
			return ov, err
		}
		ov.Removed = was.Name
		ov.add(was.Name+" no longer serves here.", "")
	}
	if officerID == 0 {
		ov.add("The position is empty.", "")
		return ov, nil
	}
	p, err := lineup.Place(ctx, tx, assignmentID, officerID, actor)
	if err != nil {
		return ov, err
	}
	if _, err := lineup.Confirm(ctx, tx, p.ID, officerID, actor); err != nil {
		return ov, err
	}
	if err := offer.CloseFor(ctx, tx, p.ID, "filled on the day", now); err != nil {
		return ov, err
	}
	if err := standby.Withdraw(ctx, tx, ov.Service.ID, officerID); err != nil && !errors.Is(err, standby.ErrNotOnList) {
		return ov, err
	}
	if err := checkin.Mark(ctx, tx, ov.Service.ID, officerID, actor, now); err != nil {
		return ov, err
	}
	ov.add(p.Name+" serves here, confirmed and checked in.", "")
	return ov, nil
}
