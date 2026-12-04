package flow

import (
	"context"
	"database/sql"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// The signed-in lineup pages (Stage 7): an officer claims an open
// morning position without having been offered it (CRC-9), and
// volunteers for or withdraws from standby (STB-1, STB-2), with no link.

// CanClaim says why an officer can't claim a position from the lineup
// page now, or returns nil if he can. It changes nothing: the page uses
// it to decide whether to show Claim, and ClaimFromLineup checks the same
// rules again inside its transaction.
//
// Errors: ErrCannotClaim (not published, an evening position, or not an
// eligible RE or deacon), lineup.ErrServiceCancelled, lineup.ErrFilled,
// lineup.ErrFrozen, lineup.ErrAlreadyServing and unavail.ErrUnavailable.
func CanClaim(ctx context.Context, q standby.Querier, s lineup.Service, a lineup.Assignment, o officer.Officer, now time.Time) error {
	switch {
	case s.Status == lineup.Cancelled || a.State == lineup.Cancelled:
		return lineup.ErrServiceCancelled
	case s.Status != lineup.Published, s.Format == "evening", !standby.Eligible(o, s.Format):
		return ErrCannotClaim // CRC-9 is for morning positions; evening ones are offered (CRC-4)
	case a.State != lineup.Open:
		return lineup.ErrFilled
	}
	late, err := pastDeadline(ctx, q, s, now)
	if err != nil {
		return err
	}
	if late {
		return lineup.ErrFrozen
	}
	if serving, err := standby.Serving(ctx, q, s.ID, o.ID); err != nil {
		return err
	} else if serving {
		return lineup.ErrAlreadyServing
	}
	if away, err := unavail.Unavailable(ctx, q, o.ID, s.Date, s.Slot()); err != nil {
		return err
	} else if away {
		return unavail.ErrUnavailable
	}
	return nil
}

// ClaimFromLineup gives an open morning position to an officer who
// claims it on the lineup page (CRC-9), in its own transaction: as by a
// claim link, first claim wins (CRC-8), it is confirmed (CRC-1), he leaves
// standby, its offers stop, and he is emailed his position with a release
// link. Errors as for CanClaim.
func ClaimFromLineup(ctx context.Context, d *sql.DB, assignmentID, officerID int64, now time.Time) (lineup.Assignment, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return lineup.Assignment{}, err
	}
	defer tx.Rollback()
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
	if err := CanClaim(ctx, tx, s, a, o, now); err != nil {
		return a, err
	}
	a, err = claim(ctx, tx, assignmentID, officerID, now, func(a lineup.Assignment) error {
		ev, err := lineup.LastEventID(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		_, err = notice.EnqueueClaimedFromLineup(ctx, tx, a.ID, officerID, ev, now)
		return err
	})
	if err != nil {
		return a, err
	}
	return a, tx.Commit()
}

// JoinStandby puts a signed-in officer on a service's standby list
// (STB-1), with the same confirmation and withdraw link as by an emailed
// link (STB-2), and offers him any position in it being offered now
// (STB-5). Errors as for standby.CanJoin.
func JoinStandby(ctx context.Context, d *sql.DB, serviceID, officerID int64, now time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = joinStandby(ctx, tx, serviceID, officerID, now, func() error {
		_, err := notice.EnqueueStandbyJoinedFromLineup(ctx, tx, serviceID, officerID, now)
		return err
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

// WithdrawStandby takes a signed-in officer off a service's standby list
// (STB-2), until the service starts. Errors: standby.ErrNotOnList,
// standby.ErrClosed (started), lineup.ErrServiceCancelled.
func WithdrawStandby(ctx context.Context, d *sql.DB, serviceID, officerID int64, now time.Time) error {
	s, err := lineup.GetService(ctx, d, serviceID)
	if err != nil {
		return err
	}
	if s.Status == lineup.Cancelled {
		return lineup.ErrServiceCancelled
	}
	starts, err := s.StartsAt()
	if err != nil {
		return err
	}
	if !now.Before(starts) {
		return standby.ErrClosed
	}
	return standby.Withdraw(ctx, d, serviceID, officerID)
}
