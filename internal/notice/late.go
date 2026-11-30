package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
)

// EnqueueLate queues the news of a release after the deadline to every
// active administrator and to the service's day-of lead, one message
// each (CRC-7, NOT-6). The lead isn't told of his own release. tokenID,
// the release link's, keeps the send keys unique to this release. It
// returns the number queued.
func EnqueueLate(ctx context.Context, q outbox.Querier, assignmentID, releasedBy, tokenID int64, now time.Time) (int, error) {
	return enqueueLate(ctx, q, assignmentID, releasedBy, strconv.FormatInt(tokenID, 10), Payload{}, now)
}

// EnqueueDeactivatedLate is EnqueueLate for a position opened after the
// deadline because its holder was deactivated (OFF-3, CRC-7). The
// message says so, rather than that he released it.
func EnqueueDeactivatedLate(ctx context.Context, q outbox.Querier, assignmentID, officerID int64, now time.Time) (int, error) {
	cause := fmt.Sprintf("deactivated-%d-%d", assignmentID, now.Unix())
	return enqueueLate(ctx, q, assignmentID, officerID, cause, Payload{Deactivated: true}, now)
}

// EnqueueUnavailableLate is EnqueueLate for a position opened after the
// deadline because its holder was marked unavailable (OFF-8, CRC-7).
func EnqueueUnavailableLate(ctx context.Context, q outbox.Querier, assignmentID, officerID int64, now time.Time) (int, error) {
	cause := fmt.Sprintf("unavailable-%d-%d", assignmentID, now.Unix())
	return enqueueLate(ctx, q, assignmentID, officerID, cause, Payload{Unavailable: true}, now)
}

// enqueueLate queues the CRC-7 messages. why carries the payload's
// Deactivated or Unavailable flag, saying why the position opened.
func enqueueLate(ctx context.Context, q outbox.Querier, assignmentID, releasedBy int64, cause string, why Payload, now time.Time) (int, error) {
	a, err := lineup.GetAssignment(ctx, q, assignmentID)
	if err != nil {
		return 0, err
	}
	to, err := access.Holders(ctx, q, access.Admin)
	if err != nil {
		return 0, err
	}
	lead, err := dayof.Lead(ctx, q, a.ServiceID)
	switch {
	case errors.Is(err, dayof.ErrNoLead):
	case err != nil:
		return 0, err
	case lead.Ref != person.OfficerRef(releasedBy):
		dup := false
		for _, p := range to {
			dup = dup || p.Ref == lead.Ref
		}
		if !dup {
			to = append(to, lead)
		}
	}
	payload, _ := json.Marshal(Payload{AssignmentID: assignmentID, ReleasedBy: releasedBy,
		Deactivated: why.Deactivated, Unavailable: why.Unavailable})
	n := 0
	for _, p := range to {
		if p.Ref == person.OfficerRef(releasedBy) {
			continue // an administrator releasing his own position knows
		}
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s", KindLate, cause, p.Ref), Channel: ChannelFor(p),
			Kind: KindLate, To: p.Ref, Payload: payload,
		}, now)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// composeLate tells an administrator or the day-of lead that a position
// was released after the deadline, naming who released it and the
// standby men (names only). It is skipped once the service has started,
// or if he no longer holds either role.
func (c Composer) composeLate(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	a, err := lineup.GetAssignment(ctx, tx, p.AssignmentID)
	if errors.Is(err, lineup.ErrNotFound) {
		return Notice{}, fmt.Errorf("%w: assignment deleted", outbox.ErrSkip)
	}
	if err != nil {
		return Notice{}, err
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return Notice{}, err
	}
	if s.Status == lineup.Cancelled {
		return Notice{}, fmt.Errorf("%w: service cancelled", outbox.ErrSkip)
	}
	starts, err := s.StartsAt()
	if err != nil {
		return Notice{}, err
	}
	if !c.now().Before(starts) {
		return Notice{}, fmt.Errorf("%w: service has started", outbox.ErrSkip)
	}
	admin, err := access.Has(ctx, tx, o.Ref, access.Admin)
	if err != nil {
		return Notice{}, err
	}
	if !admin {
		lead, err := dayof.Lead(ctx, tx, s.ID)
		if err != nil && !errors.Is(err, dayof.ErrNoLead) {
			return Notice{}, err
		}
		if err != nil || lead.Ref != o.Ref {
			return Notice{}, fmt.Errorf("%w: %s is no longer an administrator or this service's lead", outbox.ErrSkip, o.Name)
		}
	}
	by, err := officer.Get(ctx, tx, p.ReleasedBy)
	if err != nil {
		return Notice{}, err
	}
	n := Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, Position: a.Position, ReleasedBy: by.Name,
		Deactivated: p.Deactivated, Unavailable: p.Unavailable}
	sb, err := standby.List(ctx, tx, s.ID)
	if err != nil {
		return Notice{}, err
	}
	for _, e := range sb {
		n.Standby = append(n.Standby, e.Officer.Name)
	}
	return n, nil
}
