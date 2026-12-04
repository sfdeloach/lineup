package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Lineup is one service's lineup in a day's notice. It holds names only,
// never contact details (ACC-7).
type Lineup struct {
	Service     lineup.Service
	StartsAt    time.Time
	Rows        []Row // every position, in order
	Open        []Row // positions with nobody in them
	Unconfirmed []Row // men assigned who haven't confirmed
	Lead        string
	NoLead      bool // no active day-of lead (DAY-1)
	LeadAway    bool // the lead is unavailable for this service (OFF-7, DAY-1)

	Evening  bool   // an evening service: deacon assistants are arranged by the team (EVE-11)
	Preacher string // evening: the preacher, "a guest preacher", or "" if not entered

	Standby       []string // standby volunteers' names, in sign-up order (STB-6)
	StandbyTarget int      // how many the service should have (STB-4)

	DayURL string // the lead's day-of view (DAY-2), in his own final lineup only
}

// BelowTarget reports whether the service has fewer standby volunteers
// than its target (STB-4).
func (l Lineup) BelowTarget() bool { return len(l.Standby) < l.StandbyTarget }

// Name is e.g. "1st service, 9:30 am" or "Evening service, 6:00 pm".
func (l Lineup) Name() string {
	if l.Service.Format == "evening" {
		return "Evening service, " + l.StartsAt.Format("3:04 pm")
	}
	return Notice{Service: l.Service}.ServiceName() + ", " + l.StartsAt.Format("3:04 pm")
}

// Row is one position in a lineup.
type Row struct {
	Code     string // "L3"
	Position string // "Lakeside 3"
	Name     string // "" when open
	Status   string // "Confirmed", "Unconfirmed", "Open"
	Wide     bool   // an evening position: its name is longer
	Trays    string // "1 bread, 2 wine"; "" for evening positions (GEN-7)
}

// Padded is the position name padded to line up a plain-text table.
func (r Row) Padded() string {
	if r.Wide {
		return fmt.Sprintf("%-17s", r.Position)
	}
	return fmt.Sprintf("%-12s", r.Position)
}

// DateName is e.g. "Sunday, January 3, 2027".
func (n Notice) DateName() string { return n.Date.Format("Monday, January 2, 2006") }

// roleFor is the role a day's notice is for: administrators get the
// summary (NOT-3), viewers the lineup (NOT-11).
func roleFor(kind string) access.Role {
	if kind == KindSummary {
		return access.Admin
	}
	return access.Viewer
}

// EnqueueDay queues a day's notice (KindSummary, KindPublished or
// KindFrozen) to everyone now holding the role it is for, one message
// each (NOT-6). The send key is per day per person, so the services on
// one date share one message. It returns the number queued. With
// KindFrozen, each day-of lead also gets his final lineup (DAY-4,
// EnqueueLeadDay), not counted.
func EnqueueDay(ctx context.Context, q outbox.Querier, kind, date string, now time.Time) (int, error) {
	if kind != KindSummary && kind != KindPublished && kind != KindFrozen {
		return 0, fmt.Errorf("notice: %q is not a day notice", kind)
	}
	if kind == KindFrozen {
		if _, err := EnqueueLeadDay(ctx, q, date, now); err != nil {
			return 0, err
		}
	}
	ps, err := access.Holders(ctx, q, roleFor(kind))
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{Date: date})
	n := 0
	for _, p := range ps {
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s", kind, date, p.Ref), Channel: ChannelFor(p),
			Kind: kind, To: p.Ref, Payload: payload,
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

// composeDay builds a day's notice: every service on the date that isn't
// cancelled (published ones only, for KindPublished), with its lineup.
func (c Composer) composeDay(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	role := roleFor(it.Kind)
	ok, err := access.Has(ctx, tx, o.Ref, role)
	if err != nil {
		return Notice{}, err
	}
	if !ok {
		return Notice{}, fmt.Errorf("%w: %s is no longer %s", outbox.ErrSkip, o.Name, role)
	}
	date, err := lineup.ParseDate(p.Date)
	if err != nil {
		return Notice{}, fmt.Errorf("notice: payload: %w", err)
	}
	n := Notice{Kind: it.Kind, To: o, Date: time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, lineup.Zone)}
	if it.Kind == KindPublished || it.Kind == KindFrozen {
		n.LineupURL = c.BaseURL + "/lineup"
	}

	ss, err := lineup.Services(ctx, tx, p.Date)
	if err != nil {
		return Notice{}, err
	}
	var last time.Time
	for _, s := range ss {
		if s.Status == lineup.Cancelled || (it.Kind == KindPublished && s.Status != lineup.Published) {
			continue
		}
		l, err := DayLineup(ctx, tx, s)
		if err != nil {
			return Notice{}, err
		}
		n.Lineups = append(n.Lineups, l)
		if l.StartsAt.After(last) {
			last = l.StartsAt
		}
	}
	if len(n.Lineups) == 0 {
		return Notice{}, fmt.Errorf("%w: no services left on %s", outbox.ErrSkip, p.Date)
	}
	if !c.now().Before(last) {
		return Notice{}, fmt.Errorf("%w: the services have started", outbox.ErrSkip)
	}
	return n, nil
}

// DayLineup is one service's lineup with names only (ACC-7): every
// position with its man, status and trays, the standby list and the
// day-of lead. The day notices, the printable lineup (DAY-4) and the
// fallback packet (NFR-13) all show it.
func DayLineup(ctx context.Context, tx outbox.Querier, s lineup.Service) (Lineup, error) {
	starts, err := s.StartsAt()
	if err != nil {
		return Lineup{}, err
	}
	l := Lineup{Service: s, StartsAt: starts, Evening: s.Format == "evening"}
	if l.Evening {
		e, err := evening.Get(ctx, tx, s.Occasion)
		switch {
		case err == nil:
			l.Preacher = e.Preacher()
		case !errors.Is(err, evening.ErrNotEntered):
			return l, err
		}
	}
	as, err := lineup.Assignments(ctx, tx, s.ID)
	if err != nil {
		return l, err
	}
	for _, a := range as {
		r := Row{Code: a.Position.Code, Position: a.Position.Name(), Name: a.Name, Wide: a.Position.Spot != ""}
		if a.Position.HasTrays() {
			r.Trays = Notice{Position: a.Position}.Trays()
		}
		switch a.State {
		case lineup.Confirmed:
			r.Status = "Confirmed"
		case lineup.Assigned:
			r.Status = "Unconfirmed"
			l.Unconfirmed = append(l.Unconfirmed, r)
		case lineup.Open:
			r.Status = "Open"
			l.Open = append(l.Open, r)
		default:
			continue
		}
		l.Rows = append(l.Rows, r)
	}
	sb, err := standby.List(ctx, tx, s.ID)
	if err != nil {
		return l, err
	}
	for _, e := range sb {
		l.Standby = append(l.Standby, e.Officer.Name)
	}
	l.StandbyTarget = standby.Target(s.Format)
	lead, err := dayof.Lead(ctx, tx, s.ID)
	switch {
	case errors.Is(err, dayof.ErrNoLead):
		l.NoLead = true
	case err != nil:
		return l, err
	default:
		l.Lead = lead.Name
		if l.LeadAway, err = LeadAway(ctx, tx, s, lead); err != nil {
			return l, err
		}
	}
	return l, nil
}

// LeadAway reports whether a service's day-of lead is an officer marked
// unavailable for it (OFF-7, DAY-1).
func LeadAway(ctx context.Context, q unavail.Querier, s lineup.Service, lead person.Person) (bool, error) {
	if lead.Ref.Kind != person.Officer {
		return false, nil
	}
	return unavail.Unavailable(ctx, q, lead.Ref.ID, s.Date, s.Slot())
}
