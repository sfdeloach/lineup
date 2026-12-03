package dayof

import (
	"context"
	"errors"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
)

// Phase is where a service stands for the day-of view (DAY-2, DAY-3).
type Phase int

const (
	// Before: the lineup hasn't frozen yet, or isn't published.
	Before Phase = iota
	// Open: from the deadline until the service day; changes are made
	// as an administrator's override, with the men told by email.
	Open
	// Day: the service day, until midnight Eastern; check-in marks are
	// set, and changes are told in person.
	Day
	// Closed: the service day has ended, or the service is cancelled.
	Closed
)

// Window says where a service stands for the day-of view at now, and
// when the view opens (the deadline). It opens at the deadline, when the
// lineup freezes, and closes at midnight Eastern at the end of the
// service day.
func Window(ctx context.Context, q settings.Querier, s lineup.Service, now time.Time) (Phase, time.Time, error) {
	set, err := settings.Load(ctx, q)
	if err != nil {
		return Before, time.Time{}, err
	}
	due, err := set.Due(s.Date)
	if err != nil {
		return Before, time.Time{}, err
	}
	today := now.In(lineup.Zone).Format(lineup.DateLayout)
	switch {
	case s.Status == lineup.Cancelled || s.Date < today:
		return Closed, due.Deadline, nil
	case s.Status != lineup.Published || (!s.Frozen() && now.Before(due.Deadline)):
		return Before, due.Deadline, nil
	case s.Date == today:
		return Day, due.Deadline, nil
	}
	return Open, due.Deadline, nil
}

// Leads reports whether a person is the service's day-of lead now.
func Leads(ctx context.Context, q person.Querier, p person.Ref, serviceID int64) (bool, error) {
	if p.Kind != person.Officer {
		return false, nil
	}
	lead, err := Lead(ctx, q, serviceID)
	if errors.Is(err, ErrNoLead) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return lead.Ref == p, nil
}

// LeadsOf returns the published services from today (YYYY-MM-DD) on
// that an officer leads, for his My page.
func LeadsOf(ctx context.Context, q person.Querier, officerID int64, today string) ([]lineup.Service, error) {
	ss, err := lineup.UpcomingServices(ctx, q, today)
	if err != nil {
		return nil, err
	}
	var out []lineup.Service
	for _, s := range ss {
		if s.Status != lineup.Published {
			continue
		}
		ok, err := Leads(ctx, q, person.OfficerRef(officerID), s.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, s)
		}
	}
	return out, nil
}
