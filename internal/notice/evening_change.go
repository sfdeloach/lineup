package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// Changes to a published evening lineup (EVE-7, EVE-12).
const (
	// KindEveningDropped tells a man his evening position went to a
	// pastor (EVE-7). It carries no links.
	KindEveningDropped = "evening-dropped"
	// KindEveningChanged tells the day-of lead what the administrator
	// changed in an evening lineup after the deadline (EVE-7, EVE-8,
	// EVE-12; like CRC-7).
	// It is also used for the administrator's overrides of a morning
	// lineup after the deadline (GEN-6): its wording fits both formats.
	KindEveningChanged = "evening-changed"
	// KindRemoved tells a man the administrator took him out of his
	// position (GEN-6). It carries no links.
	KindRemoved = "removed"
)

// EnqueueRemoved queues the news that the administrator removed
// officerID from a position (assignmentID) in a published lineup (GEN-6).
func EnqueueRemoved(ctx context.Context, q outbox.Querier, assignmentID, officerID int64, now time.Time) (bool, error) {
	return enqueueNoLonger(ctx, q, KindRemoved, assignmentID, officerID, now)
}

// EnqueueEveningDropped queues the news that officerID no longer holds
// an evening position (assignmentID) because a pastor now serves there
// (EVE-7).
func EnqueueEveningDropped(ctx context.Context, q outbox.Querier, assignmentID, officerID int64, now time.Time) (bool, error) {
	return enqueueNoLonger(ctx, q, KindEveningDropped, assignmentID, officerID, now)
}

func enqueueNoLonger(ctx context.Context, q outbox.Querier, kind string, assignmentID, officerID int64, now time.Time) (bool, error) {
	a, err := lineup.GetAssignment(ctx, q, assignmentID)
	if err != nil {
		return false, err
	}
	to, err := person.Lookup(ctx, q, person.OfficerRef(officerID))
	if err != nil {
		return false, err
	}
	p, _ := json.Marshal(Payload{AssignmentID: assignmentID, ServiceID: a.ServiceID})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("%s:%d:%d:%d", kind, assignmentID, officerID, now.UnixNano()),
		Channel: ChannelFor(to), Kind: kind, To: to.Ref, Payload: p,
	}, now)
}

// composeDropped builds the EVE-7 and GEN-6 notices that a man no
// longer serves in a position. It is skipped once the service
// has started or is cancelled, if he holds a position in it again, and
// if he was never told of the service, as there is nothing to undo.
func (c Composer) composeDropped(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	if o.Ref.Kind != person.Officer {
		return Notice{}, fmt.Errorf("notice: %s notice addressed to %s, not an officer", it.Kind, o.Ref)
	}
	a, err := lineup.GetAssignment(ctx, tx, p.AssignmentID)
	if errors.Is(err, lineup.ErrNotFound) {
		return Notice{}, fmt.Errorf("%w: assignment deleted", outbox.ErrSkip)
	}
	if err != nil {
		return Notice{}, err
	}
	s, starts, err := liveService(ctx, tx, a.ServiceID, c.now())
	if err != nil {
		return Notice{}, err
	}
	var serving int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = ? AND officer_id = ?
		AND state IN ('assigned', 'confirmed')`, s.ID, o.Ref.ID).Scan(&serving); err != nil {
		return Notice{}, err
	}
	if serving > 0 {
		return Notice{}, fmt.Errorf("%w: %s serves in this service again", outbox.ErrSkip, o.Name)
	}
	told, err := wasTold(ctx, tx, o.Ref.ID, s.ID, it.Kind)
	if err != nil {
		return Notice{}, err
	}
	if !told {
		return Notice{}, fmt.Errorf("%w: %s was never told of this service", outbox.ErrSkip, o.Name)
	}
	off, err := officer.Get(ctx, tx, o.Ref.ID)
	if err != nil {
		return Notice{}, err
	}
	return Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, Position: a.Position,
		InRotation: s.Format == "evening" && off.Office == officer.RE}, nil
}

// liveService loads a service that is neither cancelled nor started, or
// returns outbox.ErrSkip.
func liveService(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (lineup.Service, time.Time, error) {
	s, err := lineup.GetService(ctx, tx, id)
	if err != nil {
		return s, time.Time{}, err
	}
	if s.Status == lineup.Cancelled {
		return s, time.Time{}, fmt.Errorf("%w: service cancelled", outbox.ErrSkip)
	}
	starts, err := s.StartsAt()
	if err != nil {
		return s, starts, err
	}
	if !now.Before(starts) {
		return s, starts, fmt.Errorf("%w: service has started", outbox.ErrSkip)
	}
	return s, starts, nil
}

// EnqueueEveningChanged queues one message to a published service's
// day-of lead (evening or morning) listing what the administrator changed after
// the deadline (names only, ACC-7). With no lead, nobody is told: the
// administrator made the change. It reports whether it queued one.
func EnqueueEveningChanged(ctx context.Context, q outbox.Querier, serviceID int64, changes []string, now time.Time) (bool, error) {
	if len(changes) == 0 {
		return false, nil
	}
	lead, err := dayof.Lead(ctx, q, serviceID)
	if errors.Is(err, dayof.ErrNoLead) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	p, _ := json.Marshal(Payload{ServiceID: serviceID, Changes: changes})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("%s:%d:%s:%d", KindEveningChanged, serviceID, lead.Ref, now.UnixNano()),
		Channel: ChannelFor(lead), Kind: KindEveningChanged, To: lead.Ref, Payload: p,
	}, now)
}

// composeChanged builds the lead's notice of late changes. It is skipped
// once the service has started or is cancelled, or if he is no longer
// its lead.
func (c Composer) composeChanged(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	s, starts, err := liveService(ctx, tx, p.ServiceID, c.now())
	if err != nil {
		return Notice{}, err
	}
	lead, err := dayof.Lead(ctx, tx, s.ID)
	if err != nil && !errors.Is(err, dayof.ErrNoLead) {
		return Notice{}, err
	}
	if err != nil || lead.Ref != o.Ref {
		return Notice{}, fmt.Errorf("%w: %s is no longer this service's lead", outbox.ErrSkip, o.Name)
	}
	return Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, Changes: p.Changes}, nil
}
