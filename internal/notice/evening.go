package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
)

// KindEveningMissing reminds administrators that an evening service's
// preacher and TEs present haven't been entered (GEN-5).
const KindEveningMissing = "evening-missing"

// EnqueueEveningMissing queues the GEN-5 reminder for an evening service
// to each administrator, once per service each. It returns the number
// queued.
func EnqueueEveningMissing(ctx context.Context, q outbox.Querier, serviceID int64, now time.Time) (int, error) {
	ps, err := access.Holders(ctx, q, access.Admin)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{ServiceID: serviceID})
	n := 0
	for _, p := range ps {
		ok, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%d:%s", KindEveningMissing, serviceID, p.Ref), Channel: ChannelFor(p),
			Kind: KindEveningMissing, To: p.Ref, Payload: payload,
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

// HoldWhen is when an evening lineup not entered is held back, e.g.
// "Thursday, January 7, 9:00 am".
func (n Notice) HoldWhen() string { return n.HoldAt.Format("Monday, January 2, 3:04 pm") }

// composeEveningMissing builds the GEN-5 reminder. It no longer applies
// once the entry is saved, the service is published or cancelled, or the
// service has started.
func (c Composer) composeEveningMissing(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	ok, err := access.Has(ctx, tx, o.Ref, access.Admin)
	if err != nil {
		return Notice{}, err
	}
	if !ok {
		return Notice{}, fmt.Errorf("%w: %s is no longer an administrator", outbox.ErrSkip, o.Name)
	}
	s, err := lineup.GetService(ctx, tx, p.ServiceID)
	if errors.Is(err, lineup.ErrNotFound) {
		return Notice{}, fmt.Errorf("%w: service deleted", outbox.ErrSkip)
	}
	if err != nil {
		return Notice{}, err
	}
	if s.Status != lineup.Draft {
		return Notice{}, fmt.Errorf("%w: service is %s", outbox.ErrSkip, s.Status)
	}
	if entered, err := evening.Entered(ctx, tx, s.Occasion); err != nil || entered {
		return Notice{}, errors.Join(err, fmt.Errorf("%w: entered", outbox.ErrSkip))
	}
	starts, err := s.StartsAt()
	if err != nil {
		return Notice{}, err
	}
	if !c.now().Before(starts) {
		return Notice{}, fmt.Errorf("%w: service has started", outbox.ErrSkip)
	}
	set, err := settings.Load(ctx, tx)
	if err != nil {
		return Notice{}, err
	}
	due, err := set.Due(s.Date)
	if err != nil {
		return Notice{}, err
	}
	return Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, HoldAt: due.Publish,
		EnterURL: c.BaseURL + "/admin/evening/" + s.Occasion}, nil
}
