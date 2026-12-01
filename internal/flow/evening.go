package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/settings"
)

// ErrNotEntered is returned when publishing an evening service whose
// preacher and TEs present haven't been entered (GEN-5).
var ErrNotEntered = evening.ErrNotEntered

// generateEvening makes an evening occasion's draft lineup (CAL-1,
// EVE-2, EVE-3).
func generateEvening(ctx context.Context, tx *sql.Tx, o calendar.Occasion, date time.Time, now time.Time) ([]lineup.Service, error) {
	s, f, err := lineup.GenerateEveningTx(ctx, tx, date, o.Times[0], o.Key)
	if errors.Is(err, lineup.ErrServiceExists) {
		_, err = alert.Raise(ctx, tx, "generate:"+o.Key+":"+o.Date, alert.Generate,
			fmt.Sprintf("%s, %s: its lineup wasn't generated because another evening service is already on that date. Change one of them on the calendar.",
				o.Name(), date.Format("Monday, January 2, 2006")), now)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return []lineup.Service{s}, extraAlert(ctx, tx, s, f.Extra, f.Chosen, lineup.ActorSystem, now)
}

// extraAlert alerts the administrator to each TE present beyond the
// three Lakeside spots, until he chooses which pastor doesn't serve
// (EVE-9); once he has, the alerts are closed.
func extraAlert(ctx context.Context, tx *sql.Tx, s lineup.Service, extra []evening.TE, chosen bool, actor string, now time.Time) error {
	if chosen {
		_, err := alert.AckKey(ctx, tx, fmt.Sprintf("evening-extra:%d:", s.ID), actor, now)
		return err
	}
	for _, t := range extra {
		if _, err := alert.Raise(ctx, tx, fmt.Sprintf("evening-extra:%d:%d", s.ID, t.ID), alert.Evening,
			fmt.Sprintf("%s: %s is entered as present, but the three Lakeside spots are taken by other pastors. Choose on the Evening screen which pastor doesn't serve.",
				describe(s), t.Name), now); err != nil {
			return err
		}
	}
	return nil
}

// describe names a service for an alert, e.g. "Sun Jan 17, 2027, evening".
func describe(s lineup.Service) string {
	d, err := lineup.ParseDate(s.Date)
	if err != nil {
		return s.Date
	}
	if s.Format == "evening" {
		return d.Format("Mon Jan 2, 2006") + ", evening"
	}
	return fmt.Sprintf("%s, service %d", d.Format("Mon Jan 2, 2006"), s.ServiceNo)
}

// repick builds a draft evening lineup again (EVE-3) and alerts any TE
// left over (EVE-9).
func repick(ctx context.Context, tx *sql.Tx, s lineup.Service, actor string, now time.Time) (lineup.EveningFill, error) {
	f, err := lineup.RepickEvening(ctx, tx, s.ID, actor)
	if err != nil {
		return f, err
	}
	return f, extraAlert(ctx, tx, s, f.Extra, f.Chosen, actor, now)
}

// RepickEveningDrafts picks every draft evening lineup from fromDay to
// toDay ("" for no end) again, from the entry, the rotation order and
// unavailability as they now stand (EVE-3, EVE-10). Services that have
// started are left alone. It returns the services picked again.
func RepickEveningDrafts(ctx context.Context, tx *sql.Tx, fromDay, toDay, actor string, now time.Time) ([]lineup.Service, error) {
	ss, err := lineup.EveningDrafts(ctx, tx, fromDay)
	if err != nil {
		return nil, err
	}
	var out []lineup.Service
	for _, s := range ss {
		if toDay != "" && s.Date > toDay {
			continue
		}
		if started, err := hasStarted(s, now); err != nil || started {
			if err != nil {
				return out, err
			}
			continue
		}
		if _, err := repick(ctx, tx, s, actor, now); err != nil {
			return out, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Entered is what saving an evening entry did (EnterEvening).
type Entered struct {
	Entry     evening.Entry
	Service   lineup.Service // the occasion's lineup, if generated; ID 0 if not
	Fill      lineup.EveningFill
	Published bool // it was held, or past its publish time, and is now published
	Frozen    bool // and past its deadline, so frozen too
	// Changed is set when the lineup was already published: what the
	// new entry changed in it (EVE-7, EVE-8).
	Changed *EveningEffect
}

// EnterEvening saves an evening service's preacher and TEs present
// (EVE-1) inside the caller's transaction. A draft already generated is
// picked again at once. If its publish time has passed, because the
// lineup was held for want of the entry (GEN-5), it is published now,
// and frozen too if the deadline has passed. A published lineup is
// changed in place (changePublished; EVE-7, EVE-8) until the service
// starts (ErrEveningStarted). A refused entry is a *check.Error.
func EnterEvening(ctx context.Context, tx *sql.Tx, e evening.Entry, actor string, now time.Time) (Entered, error) {
	var r Entered
	ss, err := lineup.ForOccasion(ctx, tx, e.Occasion)
	if err != nil {
		return r, err
	}
	for _, s := range ss {
		if s.Format != "evening" || s.Status != lineup.Published {
			continue
		}
		if started, err := hasStarted(s, now); err != nil || started {
			if err == nil {
				err = ErrEveningStarted
			}
			return r, err
		}
	}
	if r.Entry, err = evening.Save(ctx, tx, e, actor, now); err != nil {
		return r, err
	}
	for _, s := range ss {
		if s.Format != "evening" {
			continue
		}
		if started, err := hasStarted(s, now); err != nil || started {
			return r, err
		}
		r.Service = s
		if s.Status == lineup.Published {
			ef, err := changePublished(ctx, tx, s, r.Entry, actor, now)
			if err != nil {
				return r, err
			}
			r.Changed = &ef
			r.Fill = lineup.EveningFill{Entered: true, Extra: ef.Change.Extra, Chosen: ef.Change.Chosen}
			if err := extraAlert(ctx, tx, s, r.Fill.Extra, r.Fill.Chosen, actor, now); err != nil {
				return r, err
			}
			continue
		}
		if r.Fill, err = repick(ctx, tx, s, actor, now); err != nil {
			return r, err
		}
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return r, err
		}
		due, err := set.Due(s.Date)
		if err != nil {
			return r, err
		}
		if now.Before(due.Publish) {
			continue // the scheduler publishes it on time
		}
		if r.Frozen, err = publishLate(ctx, tx, s, due, now); err != nil {
			return r, err
		}
		r.Published = true
	}
	return r, nil
}

// publishLate publishes a draft whose publish time has passed, as the
// publish job would (GEN-4, NOT-11, STB-1), and freezes it if its
// deadline has passed too (REC-1). It reports whether it froze it.
func publishLate(ctx context.Context, tx *sql.Tx, s lineup.Service, due settings.Due, now time.Time) (bool, error) {
	if _, err := PublishService(ctx, tx, s, now); err != nil {
		return false, err
	}
	if _, err := notice.EnqueueDay(ctx, tx, notice.KindPublished, s.Date, now); err != nil {
		return false, err
	}
	if _, err := notice.EnqueueStandbyInvites(ctx, tx, s.Date, now); err != nil {
		return false, err
	}
	if err := queuePacket(ctx, tx, notice.PacketPublish, s.Date, now); err != nil {
		return false, err
	}
	if now.Before(due.Deadline) {
		return false, nil
	}
	if err := freeze(ctx, tx, s.ID, now); err != nil {
		return false, err
	}
	if _, err := offer.Close(ctx, tx, s.ID, "frozen at the deadline", now); err != nil {
		return false, err
	}
	if _, err := notice.EnqueueDay(ctx, tx, notice.KindFrozen, s.Date, now); err != nil {
		return true, err
	}
	return true, queuePacket(ctx, tx, notice.PacketFreeze, s.Date, now)
}

// holdEvening reports whether an evening service must be held back at
// publishing because nothing is entered (GEN-5), and if so alerts the
// administrator.
func holdEvening(ctx context.Context, tx *sql.Tx, s lineup.Service, now time.Time) (bool, error) {
	if s.Format != "evening" {
		return false, nil
	}
	ok, err := evening.Entered(ctx, tx, s.Occasion)
	if err != nil || ok {
		return false, err
	}
	_, err = alert.Raise(ctx, tx, fmt.Sprintf("evening-held:%d", s.ID), alert.Evening,
		fmt.Sprintf("%s: the lineup was held back, because the preacher and the pastors present haven't been entered. Enter them on the Evening screen and it is published at once.",
			describe(s)), now)
	return true, err
}

// eveningSweep is the evening part of each tick: the GEN-5 reminder for
// drafts still not entered in the two days before publishing, and moving the
// REs who served in evening services that have started to the back of
// the rotation order (EVE-4).
func eveningSweep(ctx context.Context, d *sql.DB, now time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	set, err := settings.Load(ctx, tx)
	if err != nil {
		return err
	}
	local := now.In(lineup.Zone)
	today := local.Format(lineup.DateLayout)

	drafts, err := lineup.EveningDrafts(ctx, tx, today)
	if err != nil {
		return err
	}
	for _, s := range drafts {
		if ok, err := evening.Entered(ctx, tx, s.Occasion); err != nil || ok {
			if err != nil {
				return err
			}
			continue
		}
		due, err := set.Due(s.Date)
		if err != nil {
			return err
		}
		// Only between the reminder and publishing: after that it is held,
		// with its own alert (holdEvening).
		remind := due.Publish.AddDate(0, 0, -2)
		if started, err := hasStarted(s, now); err != nil || started || now.Before(remind) || !now.Before(due.Publish) {
			if err != nil {
				return err
			}
			continue
		}
		raised, err := alert.Raise(ctx, tx, fmt.Sprintf("evening-missing:%d", s.ID), alert.Evening,
			fmt.Sprintf("%s: the preacher and the pastors present haven't been entered. Enter them by %s, or the lineup will be held back.",
				describe(s), due.Publish.Format("Mon Jan 2 3:04 pm")), now)
		if err != nil {
			return err
		}
		if raised {
			if _, err := notice.EnqueueEveningMissing(ctx, tx, s.ID, now); err != nil {
				return err
			}
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT id FROM services
		WHERE format = 'evening' AND status = 'published' AND rotated_at IS NULL AND date <= ?`, today)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s, err := lineup.GetService(ctx, tx, id)
		if err != nil {
			return err
		}
		if started, err := hasStarted(s, now); err != nil || !started {
			if err != nil {
				return err
			}
			continue
		}
		if _, err := rotation.Advance(ctx, tx, s.ID, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
