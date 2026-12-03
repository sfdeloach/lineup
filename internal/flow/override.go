package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/token"
)

// Override is what an administrator's override of one position did, or
// would do (GEN-6, STB-7, EVE-10): each change in words, for the
// administrator, who sees who is told; whether it came after the
// deadline; and the day-of lead then told ("" if none).
type Override struct {
	Service  lineup.Service
	Position string // e.g. "Lakeside 1 (L1)"
	Lines    []string
	Late     bool
	Lead     string
	Day      bool     // made on the service day from the day-of view: nobody is emailed (DAY-3)
	Removed  string   // the man taken out, if any ("" when the position was open)
	forLead  []string // the changes in words for the day-of lead, names only (ACC-7)
	leadBy   string   // the day-of lead as an actor; he isn't told his own changes
}

// add records one change in words: for the administrator, and for the
// day-of lead ("" when it isn't news to him).
func (ov *Override) add(admin, lead string) {
	ov.Lines = append(ov.Lines, admin)
	if lead != "" {
		ov.forLead = append(ov.forLead, ov.Position+": "+lead)
	}
}

// overrideStart loads a position for an override and refuses one whose
// service has started.
func overrideStart(ctx context.Context, tx *sql.Tx, assignmentID int64, now time.Time) (lineup.Assignment, Override, error) {
	var ov Override
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, ov, err
	}
	if ov.Service, err = lineup.GetService(ctx, tx, a.ServiceID); err != nil {
		return a, ov, err
	}
	ov.Position = fmt.Sprintf("%s (%s)", a.Position.Name(), a.Position.Code)
	if started, err := hasStarted(ov.Service, now); err != nil || started {
		if err == nil {
			err = ErrStarted
		}
		return a, ov, err
	}
	if ov.Late, err = pastDeadline(ctx, tx, ov.Service, now); err != nil {
		return a, ov, err
	}
	if ov.Late {
		lead, err := dayof.Lead(ctx, tx, ov.Service.ID)
		if err != nil && !errors.Is(err, dayof.ErrNoLead) {
			return a, ov, err
		}
		ov.Lead = lead.Name
		if lead.Name != "" {
			ov.leadBy = lineup.Actor(lead.Ref)
		}
	}
	return a, ov, nil
}

// Place puts an officer in an open position by the administrator's
// override, inside the caller's transaction (GEN-6, STB-7, EVE-10). In a
// draft nobody is told. In a published lineup the position's offers
// stop, he leaves the service's standby list and is emailed his
// position with confirm and release links (NOT-1), and after the
// deadline the day-of lead is told. Placing an elder in an evening
// lineup doesn't change the rotation order: he moves to the back only if
// he serves (EVE-4).
func Place(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string, now time.Time) (Override, error) {
	_, ov, err := overrideStart(ctx, tx, assignmentID, now)
	if err != nil {
		return ov, err
	}
	a, err := lineup.Place(ctx, tx, assignmentID, officerID, actor)
	if err != nil {
		return ov, err
	}
	if err := ov.placed(ctx, tx, a, officerID, now); err != nil {
		return ov, err
	}
	ov.madeBy(actor)
	return ov, ov.tellLead(ctx, tx, now)
}

// placed tells the man placed, in a published lineup, and stops the
// position's offers.
func (ov *Override) placed(ctx context.Context, tx *sql.Tx, a lineup.Assignment, officerID int64, now time.Time) error {
	if ov.Service.Status != lineup.Published {
		ov.add(a.Name+" is placed. Nobody is told until the lineup is published.", "")
		return nil
	}
	if err := offer.CloseFor(ctx, tx, a.ID, "placed by the administrator", now); err != nil {
		return err
	}
	if err := placed(ctx, tx, ov.Service, a.ID, officerID, now); err != nil {
		return err
	}
	ov.add(a.Name+" is placed and emailed his position to confirm.", a.Name+" serves (not yet confirmed).")
	return nil
}

// Remove takes the holder out of a position by the administrator's
// override, inside the caller's transaction (GEN-6). With a replacement
// (replacementID not 0) the replacement takes the position, as Place
// does, and it is never offered. Otherwise it opens. In a published
// lineup the man removed is emailed (no links) and his links for it stop
// working; an opened position is offered in tiers before the deadline,
// never to him, and isn't offered after it; and after the deadline the
// day-of lead is told. In a draft nobody is told. A pastor's evening
// position is refused (lineup.ErrPastorSpot).
func Remove(ctx context.Context, tx *sql.Tx, assignmentID, replacementID int64, actor string, now time.Time) (Override, error) {
	_, ov, err := overrideStart(ctx, tx, assignmentID, now)
	if err != nil {
		return ov, err
	}
	was, err := lineup.Remove(ctx, tx, assignmentID, actor)
	if err != nil {
		return ov, err
	}
	published := ov.Service.Status == lineup.Published
	line := was.Name + " is removed."
	if published {
		if err := token.RevokeAssignment(ctx, tx, was.ID, was.OfficerID, now); err != nil {
			return ov, err
		}
		if _, err := notice.EnqueueRemoved(ctx, tx, was.ID, was.OfficerID, now); err != nil {
			return ov, err
		}
		line = was.Name + " is removed and emailed to say so."
		if ov.Service.Format == "evening" {
			if o, err := officer.Get(ctx, tx, was.OfficerID); err == nil && o.Office == officer.RE {
				line += " He keeps his place in the rotation."
			}
		}
	}
	ov.add(line, was.Name+" no longer serves.")
	ov.Removed = was.Name
	switch {
	case replacementID != 0:
		a, err := lineup.Place(ctx, tx, assignmentID, replacementID, actor)
		if err != nil {
			return ov, err
		}
		if err := ov.placed(ctx, tx, a, replacementID, now); err != nil {
			return ov, err
		}
	case !published:
		ov.add("The position is open. Nobody is told until the lineup is published.", "")
	case ov.Late:
		ov.add("The position opens. The lineup is frozen, so it isn't offered to anyone: fill it by hand.", "It is open.")
	default:
		if _, err := offer.Open(ctx, tx, assignmentID, was.OfficerID, now, false); err != nil && !errors.Is(err, offer.ErrClosed) {
			return ov, err
		}
		then := "on-duty deacons, then off-duty deacons"
		if ov.Service.Format == "evening" {
			then = "elders not serving"
		}
		ov.add(fmt.Sprintf("The position opens and is offered to standby, then to %s. He isn't offered it again.", then), "")
	}
	ov.madeBy(actor)
	return ov, ov.tellLead(ctx, tx, now)
}

// ConfirmFor marks the holder of a position in a published lineup
// confirmed on his behalf, such as when he has phoned the administrator
// (GEN-6, CRC-1). Nothing is sent.
func ConfirmFor(ctx context.Context, tx *sql.Tx, assignmentID int64, actor string, now time.Time) (Override, error) {
	a, ov, err := overrideStart(ctx, tx, assignmentID, now)
	if err != nil {
		return ov, err
	}
	if ov.Service.Status != lineup.Published {
		return ov, ErrNotPublished
	}
	if _, err := lineup.Confirm(ctx, tx, a.ID, a.OfficerID, actor); err != nil {
		return ov, err
	}
	ov.add(a.Name+" is marked confirmed.", "")
	return ov, nil
}

// tellLead emails the day-of lead the changes made after the deadline,
// names only (ACC-7), as for an evening entry change. Nothing is sent
// when there is nothing for him (EnqueueEveningChanged).
func (ov *Override) tellLead(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if !ov.Late || len(ov.forLead) == 0 {
		return nil
	}
	_, err := notice.EnqueueEveningChanged(ctx, tx, ov.Service.ID, ov.forLead, now)
	return err
}

// madeBy notes who is making the change, so the day-of lead isn't told
// of his own changes (DAY-3).
func (ov *Override) madeBy(actor string) {
	if actor == ov.leadBy {
		ov.forLead = nil
	}
}
