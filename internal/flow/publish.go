package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
)

var (
	// ErrNotDraft is returned when publishing a service that isn't a draft.
	ErrNotDraft = errors.New("flow: service is not a draft")
)

// Publish publishes every service on a date and queues each assigned
// man's notice with his position and confirm and release links (NOT-1).
// It returns the number of those notices queued, and also sends viewers
// the day's lineup (NOT-11) and invites standby volunteers (STB-1). All
// or nothing. This is the
// by-hand publish; the scheduler publishes each service on its own
// (GEN-4).
func Publish(ctx context.Context, d *sql.DB, day string, now time.Time) (int, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	ss, err := lineup.Services(ctx, tx, day)
	if err != nil {
		return 0, err
	}
	if len(ss) == 0 {
		return 0, fmt.Errorf("flow: no services on %s", day)
	}
	queued := 0
	for _, s := range ss {
		n, err := PublishService(ctx, tx, s, now)
		if err != nil {
			return 0, err
		}
		queued += n
	}
	// Viewers get the day's lineup (NOT-11). The send key is per day, so
	// the scheduled publish won't send it again.
	if _, err := notice.EnqueueDay(ctx, tx, notice.KindPublished, day, now); err != nil {
		return 0, err
	}
	// Officers who could stand by are invited, once per date (STB-1).
	if _, err := notice.EnqueueStandbyInvites(ctx, tx, day, now); err != nil {
		return 0, err
	}
	// The fallback packet follows (NFR-13).
	if err := queuePacket(ctx, tx, notice.PacketPublish, day, now); err != nil {
		return 0, err
	}
	return queued, tx.Commit()
}

// PublishService publishes one draft service inside the caller's
// transaction and queues each assigned man's notice (NOT-1). It returns
// the number of notices queued. An evening service must have its
// preacher and TEs entered (ErrNotEntered), and its REs are picked again
// first (EVE-3); TEs are confirmed and get no notice. Positions already
// open go through the
// same release order (CRC-10); their standby tier waits its full time,
// so men answering the standby invitation get the first offer.
func PublishService(ctx context.Context, tx *sql.Tx, s lineup.Service, now time.Time) (int, error) {
	if s.Status != lineup.Draft {
		return 0, fmt.Errorf("%w: %s service %d is %s", ErrNotDraft, s.Date, s.ServiceNo, s.Status)
	}
	if s.Format == "evening" {
		// GEN-5: never without the preacher and TEs. The REs are picked
		// once more, from the order and unavailability as they now stand.
		ok, err := evening.Entered(ctx, tx, s.Occasion)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, fmt.Errorf("%w: %s evening", ErrNotEntered, s.Date)
		}
		if _, err := repick(ctx, tx, s, lineup.ActorSystem, now); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE services SET status = 'published' WHERE id = ? AND status = 'draft'`, s.ID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, fmt.Errorf("%w: service %d changed", ErrNotDraft, s.ID)
	}
	as, err := lineup.Assignments(ctx, tx, s.ID)
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, a := range as {
		if a.State == lineup.Open {
			if _, err := offer.Open(ctx, tx, a.ID, 0, now, true); err != nil && !errors.Is(err, offer.ErrClosed) {
				return 0, err
			}
			continue
		}
		if a.State != lineup.Assigned {
			continue
		}
		ok, err := notice.EnqueueAssigned(ctx, tx, a, now)
		if err != nil {
			return 0, err
		}
		if ok {
			queued++
		}
	}
	return queued, leadAwayAlert(ctx, tx, s, now)
}

// leadAwayAlert alerts the administrator when a service's day-of lead is
// unavailable for it (DAY-1, OFF-7). The lead isn't changed.
func leadAwayAlert(ctx context.Context, tx *sql.Tx, s lineup.Service, now time.Time) error {
	lead, err := dayof.Lead(ctx, tx, s.ID)
	if errors.Is(err, dayof.ErrNoLead) {
		return nil // the deadline summary says so
	}
	if err != nil {
		return err
	}
	away, err := notice.LeadAway(ctx, tx, s, lead)
	if err != nil || !away {
		return err
	}
	_, err = alert.Raise(ctx, tx, fmt.Sprintf("lead-away:%d:%d", s.ID, lead.Ref.ID), alert.DayOfLead,
		fmt.Sprintf("%s: the day-of lead, %s, is marked unavailable for this service. Choose another lead for it on the Day-of leads screen.",
			describe(s), lead.Name), now)
	return err
}
