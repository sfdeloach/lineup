package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// KindAlertDigest emails an administrator the alerts raised since the
// last such email that are still open (NFR-10), once a day.
const KindAlertDigest = "alert-digest"

// EnqueueAlertDigests queues the day's alert email to each administrator,
// listing alertIDs, one message each (NOT-6). The send key is per day per
// person, so a day has one. It returns how many were queued.
func EnqueueAlertDigests(ctx context.Context, q outbox.Querier, date string, alertIDs []int64, now time.Time) (int, error) {
	ps, err := access.Holders(ctx, q, access.Admin)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{Date: date, AlertIDs: alertIDs})
	n := 0
	for _, p := range ps {
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s", KindAlertDigest, date, p.Ref), Channel: ChannelFor(p),
			Kind: KindAlertDigest, To: p.Ref, Payload: payload,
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

// composeDigest builds the alert email. It is skipped once every alert
// it lists has been marked seen, or if he is no longer an administrator.
func (c Composer) composeDigest(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	admin, err := access.Has(ctx, tx, o.Ref, access.Admin)
	if err != nil {
		return Notice{}, err
	}
	if !admin {
		return Notice{}, fmt.Errorf("%w: %s is no longer an administrator", outbox.ErrSkip, o.Name)
	}
	as, err := alert.OpenOf(ctx, tx, p.AlertIDs)
	if err != nil {
		return Notice{}, err
	}
	if len(as) == 0 {
		return Notice{}, fmt.Errorf("%w: every alert has been seen", outbox.ErrSkip)
	}
	n := Notice{Kind: it.Kind, To: o, AlertsURL: c.BaseURL + "/admin/alerts"}
	for _, a := range as {
		n.Alerts = append(n.Alerts, AlertLine{When: a.CreatedAt.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm"), Message: a.Message})
	}
	return n, nil
}

// AlertLine is one alert in the alert email.
type AlertLine struct{ When, Message string }

// What names a queued message's kind in a few words, for the
// administrator's failed-send alert (NOT-9).
func What(kind string) string {
	switch kind {
	case KindAssigned:
		return "his position"
	case KindReminder:
		return "a reminder to confirm"
	case KindReleased:
		return "his release confirmation"
	case KindStandbyInvite:
		return "a standby invitation"
	case KindStandbyJoined:
		return "his standby confirmation"
	case KindOffer:
		return "an offer of a position"
	case KindClaimed:
		return "his claimed position"
	case KindLate:
		return "a release after the deadline"
	case KindSummary:
		return "the deadline summary"
	case KindPublished:
		return "the published lineup"
	case KindPacket:
		return "the fallback packet"
	case KindLeadLineup:
		return "his final lineup as day-of lead"
	case KindFrozen:
		return "the final lineup"
	case KindCancelled:
		return "a cancelled or moved service"
	case KindUnavailable:
		return "his unavailability"
	case KindEveningMissing:
		return "the evening reminder"
	case KindEveningDropped, KindRemoved:
		return "a position he no longer holds"
	case KindEveningChanged:
		return "changes after the deadline"
	case KindAlertDigest:
		return "the daily alert email"
	}
	return kind
}

// ServiceDate is the service an outbox item is about, as "Sun Jan 3",
// or "" if it isn't about one.
func ServiceDate(ctx context.Context, q outbox.Querier, it outbox.Item) string {
	var p Payload
	if json.Unmarshal(it.Payload, &p) != nil {
		return ""
	}
	if p.AssignmentID != 0 && p.ServiceID == 0 {
		if a, err := lineup.GetAssignment(ctx, q, p.AssignmentID); err == nil {
			p.ServiceID = a.ServiceID
		}
	}
	day := p.Date
	if p.ServiceID != 0 {
		s, err := lineup.GetService(ctx, q, p.ServiceID)
		if err != nil && !errors.Is(err, lineup.ErrNotFound) {
			return ""
		}
		day = s.Date
	}
	if t, err := lineup.ParseDate(day); err == nil && day != "" {
		return t.Format("Mon Jan 2")
	}
	return ""
}
