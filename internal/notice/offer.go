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
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// EnqueueOffer queues the offer of an open position to one officer
// (CRC-3 to CRC-5, NOT-4). The send key is per opening per officer, so
// nobody is sent the same offer twice.
func EnqueueOffer(ctx context.Context, q outbox.Querier, openingID, assignmentID, officerID int64, now time.Time) (bool, error) {
	payload, _ := json.Marshal(Payload{AssignmentID: assignmentID, OpeningID: openingID})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("%s:%d:%d", KindOffer, openingID, officerID),
		Channel: outbox.Email, Kind: KindOffer, To: person.OfficerRef(officerID), Payload: payload,
	}, now)
}

// Deadline is the confirmation deadline for a service (REC-1): claims
// and offers stop then.
func Deadline(ctx context.Context, q settings.Querier, s lineup.Service) (time.Time, error) {
	set, err := settings.Load(ctx, q)
	if err != nil {
		return time.Time{}, err
	}
	due, err := set.Due(s.Date)
	if err != nil {
		return time.Time{}, err
	}
	return due.Deadline, nil
}

// composeOffer builds an offer with a claim link valid until the
// deadline (ACC-5). It is skipped once the position is filled, the
// lineup is frozen, or the man is now serving in the service.
func (c Composer) composeOffer(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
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
	if a.State != lineup.Open {
		return Notice{}, fmt.Errorf("%w: %s is no longer open", outbox.ErrSkip, a.Position.Code)
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return Notice{}, err
	}
	if s.Status != lineup.Published {
		return Notice{}, fmt.Errorf("%w: service is %s", outbox.ErrSkip, s.Status)
	}
	deadline, err := Deadline(ctx, tx, s)
	if err != nil {
		return Notice{}, err
	}
	if s.Frozen() || !c.now().Before(deadline) {
		return Notice{}, fmt.Errorf("%w: the deadline has passed", outbox.ErrSkip)
	}
	serving, err := standby.Serving(ctx, tx, s.ID, o.Ref.ID)
	if err != nil {
		return Notice{}, err
	}
	if serving {
		return Notice{}, fmt.Errorf("%w: %s is now serving in this service", outbox.ErrSkip, o.Name)
	}
	starts, err := s.StartsAt()
	if err != nil {
		return Notice{}, err
	}
	claim, err := token.New(ctx, tx, a.ID, o.Ref.ID, token.Claim, deadline)
	if err != nil {
		return Notice{}, err
	}
	return Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, Position: a.Position, Deadline: deadline,
		GuideURL: c.BaseURL + "/guide/" + a.Position.Code, ClaimURL: c.BaseURL + "/a/" + claim}, nil
}
