package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// EnqueueCancelled tells one man that a published service he was
// serving in (assignmentID) or standing by for (assignmentID 0) has been
// cancelled, or moved to movedTo (YYYY-MM-DD) (CAL-5).
func EnqueueCancelled(ctx context.Context, q outbox.Querier, serviceID, assignmentID, officerID int64, movedTo string, now time.Time) (bool, error) {
	to, err := person.Lookup(ctx, q, person.OfficerRef(officerID))
	if err != nil {
		return false, err
	}
	p, _ := json.Marshal(Payload{ServiceID: serviceID, AssignmentID: assignmentID, MovedTo: movedTo,
		Standby: assignmentID == 0})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("cancelled:svc:%d:%d", serviceID, officerID), Channel: ChannelFor(to),
		Kind: KindCancelled, To: to.Ref, Payload: p,
	}, now)
}

// composeCancelled builds the notice of a moved or cancelled service.
// It carries no links. It is skipped once the service's start time has
// passed, and for a man serving who was never sent anything about the
// service, as there is nothing to tell.
func (c Composer) composeCancelled(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	if o.Ref.Kind != person.Officer {
		return Notice{}, fmt.Errorf("notice: %s notice addressed to %s, not an officer", it.Kind, o.Ref)
	}
	s, err := lineup.GetService(ctx, tx, p.ServiceID)
	if errors.Is(err, lineup.ErrNotFound) {
		return Notice{}, fmt.Errorf("%w: service deleted", outbox.ErrSkip)
	}
	if err != nil {
		return Notice{}, err
	}
	starts, err := s.StartsAt()
	if err != nil {
		return Notice{}, err
	}
	if !c.now().Before(starts) {
		return Notice{}, fmt.Errorf("%w: service time has passed", outbox.ErrSkip)
	}
	// A man serving who was never sent anything about this service
	// (his notice was still held, paused or queued, when it was
	// cancelled, and then skipped) has nothing to be told. A man on
	// standby signed up himself, so he always is.
	if !p.Standby {
		told, err := wasTold(ctx, tx, o.Ref.ID, s.ID, KindCancelled)
		if err != nil {
			return Notice{}, err
		}
		if !told {
			return Notice{}, fmt.Errorf("%w: %s was never told of this service", outbox.ErrSkip, o.Name)
		}
	}
	n := Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, OnStandby: p.Standby}
	if p.AssignmentID != 0 {
		a, err := lineup.GetAssignment(ctx, tx, p.AssignmentID)
		if err != nil {
			return Notice{}, err
		}
		n.Position = a.Position
	}
	if p.MovedTo != "" {
		d, err := lineup.ParseDate(p.MovedTo)
		if err != nil {
			return Notice{}, err
		}
		n.MovedTo = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, lineup.Zone)
	}
	return n, nil
}

// Moved reports whether the service was moved rather than cancelled.
func (n Notice) Moved() bool { return !n.MovedTo.IsZero() }

// SameDay reports whether a move kept the date and changed only the time.
func (n Notice) SameDay() bool {
	return n.Moved() && n.MovedTo.Format(lineup.DateLayout) == n.StartsAt.Format(lineup.DateLayout)
}

// MovedToDate is e.g. "Sunday, January 10, 2027".
func (n Notice) MovedToDate() string { return n.MovedTo.Format("Monday, January 2, 2006") }

// MovedToShort is e.g. "Sun Jan 10".
func (n Notice) MovedToShort() string { return n.MovedTo.Format("Mon Jan 2") }

// wasTold reports whether an officer has been sent any message about a
// service, other than one of kind except.
func wasTold(ctx context.Context, tx *sql.Tx, officerID, serviceID int64, except string) (bool, error) {
	var told bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM outbox
			WHERE officer_id = ?1 AND status = 'sent' AND kind <> ?3
			  AND (json_extract(payload, '$.service_id') = ?2
			       OR json_extract(payload, '$.assignment_id') IN
			          (SELECT id FROM assignments WHERE service_id = ?2)))`,
		officerID, serviceID, except).Scan(&told)
	return told, err
}
