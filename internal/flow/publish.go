package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
)

// ErrNotDraft is returned when publishing a service that isn't a draft.
var ErrNotDraft = errors.New("flow: service is not a draft")

// Publish publishes every service on a date and queues each assigned
// man's notice with his position and confirm and release links (NOT-1).
// It returns the number of notices queued. All or nothing.
//
// The scheduled publish (GEN-4) and offers for positions already open
// (CRC-10) are not built yet; this is run by hand.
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
		if s.Status != lineup.Draft {
			return 0, fmt.Errorf("%w: %s service %d is %s", ErrNotDraft, s.Date, s.ServiceNo, s.Status)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE services SET status = 'published' WHERE id = ? AND status = 'draft'`, s.ID); err != nil {
			return 0, err
		}
		as, err := lineup.Assignments(ctx, tx, s.ID)
		if err != nil {
			return 0, err
		}
		for _, a := range as {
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
	}
	return queued, tx.Commit()
}
