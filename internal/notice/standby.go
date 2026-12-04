package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Signup is one service an officer may stand by for, with his sign-up
// link (STB-1).
type Signup struct {
	Service  lineup.Service
	StartsAt time.Time
	URL      string
}

// Name is e.g. "1st service, 9:30 am".
func (s Signup) Name() string {
	return Notice{Service: s.Service}.ServiceName() + ", " + s.StartsAt.Format("3:04 pm")
}

// joinable lists the services on a date an officer could join the
// standby list of now (STB-1).
func joinable(ctx context.Context, q standby.Querier, o officer.Officer, ss []lineup.Service, now time.Time) ([]lineup.Service, error) {
	var out []lineup.Service
	for _, s := range ss {
		err := standby.CanJoin(ctx, q, s, o, now)
		if err == nil {
			out = append(out, s)
			continue
		}
		if !errors.Is(err, standby.ErrClosed) && !errors.Is(err, standby.ErrIneligible) &&
			!errors.Is(err, standby.ErrServing) && !errors.Is(err, standby.ErrAlready) &&
			!errors.Is(err, standby.ErrFull) && !errors.Is(err, unavail.ErrUnavailable) {
			return nil, err
		}
	}
	return out, nil
}

// EnqueueStandbyInvites queues the day's standby invitation (STB-1) to
// every active officer who could stand by for at least one published
// service on the date, one message each (NOT-6). It returns the number
// queued. The send key is per date per officer, so it is sent once.
func EnqueueStandbyInvites(ctx context.Context, q outbox.Querier, date string, now time.Time) (int, error) {
	ss, err := lineup.Services(ctx, q, date)
	if err != nil {
		return 0, err
	}
	offs, err := officer.List(ctx, q)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{Date: date})
	n := 0
	for _, o := range offs {
		js, err := joinable(ctx, q, o, ss, now)
		if err != nil {
			return n, err
		}
		if len(js) == 0 {
			continue
		}
		p := person.FromOfficer(o)
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s", KindStandbyInvite, date, p.Ref), Channel: ChannelFor(p),
			Kind: KindStandbyInvite, To: p.Ref, Payload: payload,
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

// EnqueueStandbyJoined queues the confirmation that a man is on a
// service's standby list, with his withdraw link (STB-2). joinTokenID
// keeps the send key unique to this sign-up.
func EnqueueStandbyJoined(ctx context.Context, q outbox.Querier, serviceID, officerID, joinTokenID int64, now time.Time) (bool, error) {
	payload, _ := json.Marshal(Payload{ServiceID: serviceID})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("%s:%d:%d:%d", KindStandbyJoined, serviceID, officerID, joinTokenID),
		Channel: outbox.Email, Kind: KindStandbyJoined, To: person.OfficerRef(officerID), Payload: payload,
	}, now)
}

// EnqueueStandbyJoinedFromLineup is EnqueueStandbyJoined for a sign-up
// made on the signed-in lineup page, which has no link (STB-1). The send
// key holds the time and a count of his earlier sign-ups there for the
// service (the outbox may have pruned some), so joining, withdrawing and
// joining again sends each confirmation. Call it inside the sign-up's
// write transaction.
func EnqueueStandbyJoinedFromLineup(ctx context.Context, q outbox.Querier, serviceID, officerID int64, now time.Time) (bool, error) {
	prefix := fmt.Sprintf("%s:%d:%d:p", KindStandbyJoined, serviceID, officerID)
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE send_key LIKE ? || '%'`, prefix).Scan(&n); err != nil {
		return false, err
	}
	payload, _ := json.Marshal(Payload{ServiceID: serviceID})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: fmt.Sprintf("%s%d-%d", prefix, now.UnixNano(), n+1),
		Channel: outbox.Email, Kind: KindStandbyJoined, To: person.OfficerRef(officerID), Payload: payload,
	}, now)
}

// composeInvite lists the services the officer can still stand by for,
// each with a sign-up link valid until that service starts (STB-1,
// STB-2). It is skipped if there are none left.
func (c Composer) composeInvite(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	if o.Ref.Kind != person.Officer {
		return Notice{}, fmt.Errorf("notice: %s notice addressed to %s, not an officer", it.Kind, o.Ref)
	}
	off, err := officer.Get(ctx, tx, o.Ref.ID)
	if err != nil {
		return Notice{}, err
	}
	date, err := lineup.ParseDate(p.Date)
	if err != nil {
		return Notice{}, fmt.Errorf("notice: payload: %w", err)
	}
	ss, err := lineup.Services(ctx, tx, p.Date)
	if err != nil {
		return Notice{}, err
	}
	js, err := joinable(ctx, tx, off, ss, c.now())
	if err != nil {
		return Notice{}, err
	}
	if len(js) == 0 {
		return Notice{}, fmt.Errorf("%w: no standby places open to %s on %s", outbox.ErrSkip, o.Name, p.Date)
	}
	n := Notice{Kind: it.Kind, To: o, Date: time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, lineup.Zone)}
	for _, s := range js {
		starts, err := s.StartsAt()
		if err != nil {
			return Notice{}, err
		}
		tok, err := token.NewForService(ctx, tx, s.ID, off.ID, token.StandbyJoin, starts)
		if err != nil {
			return Notice{}, err
		}
		n.Signups = append(n.Signups, Signup{Service: s, StartsAt: starts, URL: c.BaseURL + "/a/" + tok})
		n.GuideURL = c.BaseURL + "/guide/standby"
		n.LineupURL = c.BaseURL + "/lineup"
	}
	return n, nil
}

// composeJoined confirms a man is on standby, with a withdraw link valid
// until the service starts (STB-2). It is skipped if he has left the
// list, or the service has started or been cancelled.
func (c Composer) composeJoined(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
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
	on, err := standby.On(ctx, tx, s.ID, o.Ref.ID)
	if err != nil {
		return Notice{}, err
	}
	if !on {
		return Notice{}, fmt.Errorf("%w: %s is no longer on standby", outbox.ErrSkip, o.Name)
	}
	tok, err := token.NewForService(ctx, tx, s.ID, o.Ref.ID, token.StandbyWithdraw, starts)
	if err != nil {
		return Notice{}, err
	}
	return Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, WithdrawURL: c.BaseURL + "/a/" + tok,
		GuideURL: c.BaseURL + "/guide/standby"}, nil
}
