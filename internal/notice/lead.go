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
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// KindLeadLineup is the final lineup for a day-of lead (DAY-4): at the
// deadline each lead gets the services he leads on that date, with the
// standby lists, names only (ACC-7), so he has it on paper by the day
// before without signing in.
const KindLeadLineup = "lead-lineup"

// EnqueueLeadDay queues the final lineup to each day-of lead of the
// date's services, one message per lead (NOT-6). The send key is per
// date per lead, so it is sent once.
func EnqueueLeadDay(ctx context.Context, q outbox.Querier, date string, now time.Time) (int, error) {
	ss, err := lineup.Services(ctx, q, date)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{Date: date})
	seen := map[person.Ref]bool{}
	n := 0
	for _, s := range ss {
		if s.Status == lineup.Cancelled {
			continue
		}
		p, err := dayof.Lead(ctx, q, s.ID)
		if errors.Is(err, dayof.ErrNoLead) {
			continue // the summary already says so (NOT-3)
		}
		if err != nil {
			return n, err
		}
		if seen[p.Ref] {
			continue
		}
		seen[p.Ref] = true
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s", KindLeadLineup, date, p.Ref), Channel: ChannelFor(p),
			Kind: KindLeadLineup, To: p.Ref, Payload: payload,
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

// composeLeadDay builds a lead's final lineup: the date's published
// services he still leads. If he leads none of them any more, it is
// skipped.
func (c Composer) composeLeadDay(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	date, err := lineup.ParseDate(p.Date)
	if err != nil {
		return Notice{}, fmt.Errorf("notice: payload: %w", err)
	}
	n := Notice{Kind: it.Kind, To: o, Date: time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, lineup.Zone)}
	ss, err := lineup.Services(ctx, tx, p.Date)
	if err != nil {
		return Notice{}, err
	}
	var last time.Time
	for _, s := range ss {
		if s.Status != lineup.Published {
			continue
		}
		lead, err := dayof.Lead(ctx, tx, s.ID)
		if errors.Is(err, dayof.ErrNoLead) || (err == nil && lead.Ref != o.Ref) {
			continue
		}
		if err != nil {
			return Notice{}, err
		}
		l, err := DayLineup(ctx, tx, s)
		if err != nil {
			return Notice{}, err
		}
		l.DayURL = fmt.Sprintf("%s/day/%d", c.BaseURL, s.ID)
		n.Lineups = append(n.Lineups, l)
		if l.StartsAt.After(last) {
			last = l.StartsAt
		}
	}
	if len(n.Lineups) == 0 {
		return Notice{}, fmt.Errorf("%w: %s no longer leads a service on %s", outbox.ErrSkip, o.Name, p.Date)
	}
	if !c.now().Before(last) {
		return Notice{}, fmt.Errorf("%w: the services have started", outbox.ErrSkip)
	}
	return n, nil
}
