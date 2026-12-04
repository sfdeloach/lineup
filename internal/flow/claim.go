package flow

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// ErrCannotClaim is returned when an officer may not take this position:
// inactive, a TE for a morning position (OFF-4), or not an RE for an
// evening one (CRC-4; deacons only by administrator override).
var ErrCannotClaim = errors.New("flow: you can't claim this position")

// Claim gives an open position to an officer inside the caller's
// transaction (CRC-8): it becomes his, confirmed (CRC-1). He leaves the
// service's standby list, the position's opening is filled, and he is
// sent his position with a release link. Any eligible officer may claim,
// offered or not (CRC-9). Claims stop at the deadline (REC-1).
//
// claimID makes his confirmation's send key unique: the claim token's ID.
//
// Errors: lineup.ErrFilled (someone was first), lineup.ErrFrozen (past
// the deadline), lineup.ErrAlreadyServing, ErrCannotClaim,
// unavail.ErrUnavailable and
// lineup.ErrServiceCancelled.
func Claim(ctx context.Context, tx *sql.Tx, assignmentID, officerID, claimID int64, now time.Time) (lineup.Assignment, error) {
	return claim(ctx, tx, assignmentID, officerID, now, func(a lineup.Assignment) error {
		_, err := notice.EnqueueClaimed(ctx, tx, a.ID, officerID, claimID, now)
		return err
	})
}

// claim is Claim with the confirmation queued by tell, once the position
// is his.
func claim(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, now time.Time, tell func(lineup.Assignment) error) (lineup.Assignment, error) {
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, err
	}
	o, err := officer.Get(ctx, tx, officerID)
	if err != nil {
		return a, err
	}
	if !standby.Eligible(o, s.Format) {
		return a, ErrCannotClaim
	}
	if away, err := unavail.Unavailable(ctx, tx, officerID, s.Date, s.Slot()); err != nil {
		return a, err
	} else if away {
		return a, unavail.ErrUnavailable // OFF-7
	}
	deadline, err := notice.Deadline(ctx, tx, s)
	if err != nil {
		return a, err
	}
	if a.State == lineup.Open && !now.Before(deadline) {
		return a, lineup.ErrFrozen
	}
	if a, err = lineup.Claim(ctx, tx, assignmentID, officerID, lineup.OfficerActor(officerID)); err != nil {
		return a, err
	}
	if err := standby.Withdraw(ctx, tx, s.ID, officerID); err != nil && !errors.Is(err, standby.ErrNotOnList) {
		return a, err
	}
	if err := offer.Fill(ctx, tx, a.ID, now); err != nil {
		return a, err
	}
	return a, tell(a)
}
