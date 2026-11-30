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

// Item is one service, and position if any, in a list in a notice.
type Item struct {
	When     string // e.g. "Sunday, January 3, 2027, 9:30 am"
	Service  string // e.g. "1st service"
	Position string // e.g. "Lakeside 1 (L1)"; "" for a standby place
}

// EnqueueUnavailable tells a man, once for an unavailability entry
// (entryID), that the administrator has marked him unavailable, and
// which positions that released and which standby lists he left
// (OFF-8). It carries no links. dates and services describe the entry.
func EnqueueUnavailable(ctx context.Context, q outbox.Querier, entryID, officerID int64, dates, services string,
	released, leftStandby []int64, now time.Time) (bool, error) {
	to, err := person.Lookup(ctx, q, person.OfficerRef(officerID))
	if err != nil {
		return false, err
	}
	p, _ := json.Marshal(Payload{AwayDates: dates, AwayServices: services, Released: released, LeftStandby: leftStandby})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("unavailable:%d:%d", entryID, officerID), Channel: ChannelFor(to),
		Kind: KindUnavailable, To: to.Ref, Payload: p,
	}, now)
}

// composeUnavailable builds the notice of being marked unavailable.
// Services cancelled or started since are left out; if nothing is left
// it is skipped.
func (c Composer) composeUnavailable(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	if o.Ref.Kind != person.Officer {
		return Notice{}, fmt.Errorf("notice: %s notice addressed to %s, not an officer", it.Kind, o.Ref)
	}
	n := Notice{Kind: it.Kind, To: o, AwayDates: p.AwayDates, AwayServices: p.AwayServices}
	item := func(serviceID int64, a *lineup.Assignment) (Item, bool, error) {
		s, err := lineup.GetService(ctx, tx, serviceID)
		if errors.Is(err, lineup.ErrNotFound) {
			return Item{}, false, nil
		}
		if err != nil {
			return Item{}, false, err
		}
		starts, err := s.StartsAt()
		if err != nil {
			return Item{}, false, err
		}
		if s.Status == lineup.Cancelled || !c.now().Before(starts) {
			return Item{}, false, nil
		}
		x := Notice{Service: s, StartsAt: starts}
		i := Item{When: x.When(), Service: x.ServiceName()}
		if a != nil {
			x.Position = a.Position
			i.Position = x.PositionName() + " (" + a.Position.Code + ")"
		}
		return i, true, nil
	}
	for _, id := range p.Released {
		a, err := lineup.GetAssignment(ctx, tx, id)
		if errors.Is(err, lineup.ErrNotFound) {
			continue
		}
		if err != nil {
			return Notice{}, err
		}
		i, ok, err := item(a.ServiceID, &a)
		if err != nil {
			return Notice{}, err
		}
		if ok {
			n.Released = append(n.Released, i)
		}
	}
	for _, id := range p.LeftStandby {
		i, ok, err := item(id, nil)
		if err != nil {
			return Notice{}, err
		}
		if ok {
			n.LeftStandby = append(n.LeftStandby, i)
		}
	}
	if len(n.Released) == 0 && len(n.LeftStandby) == 0 {
		return Notice{}, fmt.Errorf("%w: those services are cancelled or past", outbox.ErrSkip)
	}
	return n, nil
}
