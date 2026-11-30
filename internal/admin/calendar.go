package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/settings"
)

// NeedsConfirm is returned, with nothing changed, when a calendar change
// would cancel published lineups (CAL-5). Make the change again with
// confirm set to go ahead.
type NeedsConfirm struct{ Impact flow.Impact }

func (e *NeedsConfirm) Error() string {
	return fmt.Sprintf("admin: the change cancels %d published lineups and tells %d men; confirm it",
		len(e.Impact.Published), e.Impact.Men)
}

// ErrStarted is returned when a calendar change would touch a service
// that has started.
var ErrStarted = flow.ErrStarted

// reconcile brings each occasion's services into line, after the
// calendar change already made in tx, unless that would cancel a
// published lineup without confirm.
func reconcile(ctx context.Context, tx *sql.Tx, a Actor, keys []string, confirm bool, now time.Time) error {
	var all flow.Impact
	for _, k := range keys {
		im, err := flow.ImpactOf(ctx, tx, k, now)
		if err != nil {
			return err
		}
		if im.Started {
			return ErrStarted
		}
		all.Drafts = append(all.Drafts, im.Drafts...)
		all.Published = append(all.Published, im.Published...)
		all.Men += im.Men
		if im.MovedTo != "" {
			all.MovedTo = im.MovedTo
		}
	}
	if len(all.Published) > 0 && !confirm {
		return &NeedsConfirm{Impact: all}
	}
	for _, k := range keys {
		if _, err := flow.Reconcile(ctx, tx, k, a.By, now); err != nil {
			return err
		}
	}
	return nil
}

func today(now time.Time) string { return now.In(lineup.Zone).Format(lineup.DateLayout) }

// describe is an occasion as the audit log names it, such as
// "Communion Sunday morning, 2027-01 (2027-01-morning)".
func describe(o calendar.Occasion) string {
	return fmt.Sprintf("%s (%s)", o.Name(), o.Key)
}

func state(o calendar.Occasion) string {
	switch o.Source {
	case calendar.Cancelled:
		return "cancelled"
	case calendar.ByRule:
		return "by the rule"
	}
	return "changed"
}

func occasionFields(old, now calendar.Occasion) []audit.Field {
	return []audit.Field{
		{Name: "status", Old: state(old), New: state(now)},
		{Name: "date", Old: old.Date, New: now.Date},
		{Name: "format", Old: old.Format, New: now.Format},
		{Name: "times", Old: strings.Join(old.Times, ", "), New: strings.Join(now.Times, ", ")},
	}
}

// SetLigonier records a year's Ligonier Sunday, or clears it with "",
// and moves that year's morning services to match (CAL-4).
func SetLigonier(ctx context.Context, d *sql.DB, a Actor, year int, date string, confirm bool, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		keys := make([]string, 12)
		for m := range keys {
			keys[m] = fmt.Sprintf("%04d-%02d-morning", year, m+1)
			o, err := calendar.Find(ctx, tx, set.Calendar, keys[m])
			if err != nil {
				return err
			}
			if _, err := flow.Adopt(ctx, tx, o); err != nil {
				return err
			}
		}
		old, err := calendar.SetLigonier(ctx, tx, year, date, a.By, now)
		if err != nil || old == date {
			return err
		}
		if err := reconcile(ctx, tx, a, keys, confirm, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Calendar, int64(year), fmt.Sprintf("Ligonier Sunday %d", year), "set",
			audit.Diff(audit.Field{Name: "date", Old: old, New: date}), now)
	})
}

// ChangeOccasion moves, retimes or cancels one occasion, by the rule or
// added (CAL-3). A change that leaves a rule occasion as the rule has it
// puts it back on the rule. Its services follow at once (Reconcile);
// cancelling a published one needs confirm (CAL-5). Problems are a
// *check.Error keyed date, format, time1 and time2.
func ChangeOccasion(ctx context.Context, d *sql.DB, a Actor, key string, c calendar.Change, confirm bool, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		old, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		if _, err := flow.Adopt(ctx, tx, old); err != nil {
			return err
		}
		if c.Cancelled && old.Kind == calendar.KindAdded {
			return errors.New("admin: an added service is removed, not cancelled")
		}
		p, err := calendar.Check(ctx, tx, set.Calendar, key, c, today(now))
		if err != nil {
			return err
		}
		if err := p.Err(); err != nil {
			return err
		}
		action := "change"
		switch {
		case old.Kind == calendar.KindAdded:
			c.ID, c.Occurrence = old.ChangeID, ""
			_, err = calendar.Save(ctx, tx, c, a.By, now)
		case calendar.SameAsRule(set.Calendar, old, c):
			action = "reset"
			err = calendar.Reset(ctx, tx, key)
		default:
			if c.Cancelled {
				action = "cancel"
			}
			c.Occurrence = key
			_, err = calendar.Save(ctx, tx, c, a.By, now)
		}
		if err != nil {
			return err
		}
		updated, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		diff := audit.Diff(occasionFields(old, updated)...)
		if diff == "" {
			return nil
		}
		if err := reconcile(ctx, tx, a, []string{key}, confirm, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Calendar, updated.ChangeID, describe(updated), action, diff, now)
	})
}

// ResetOccasion puts a changed or cancelled rule occasion back on the
// rule (CAL-3). Its services follow, as for ChangeOccasion.
func ResetOccasion(ctx context.Context, d *sql.DB, a Actor, key string, confirm bool, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		old, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		if old.Kind == calendar.KindAdded || old.Source == calendar.ByRule {
			return nil
		}
		if _, err := flow.Adopt(ctx, tx, old); err != nil {
			return err
		}
		if err := calendar.Reset(ctx, tx, key); err != nil {
			return err
		}
		updated, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		if err := reconcile(ctx, tx, a, []string{key}, confirm, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Calendar, old.ChangeID, describe(updated), "reset",
			audit.Diff(occasionFields(old, updated)...), now)
	})
}

// AddService adds an occasion not in the rule (CAL-3), and generates its
// lineup at once if it falls within generate_days. It returns its key.
func AddService(ctx context.Context, d *sql.DB, a Actor, c calendar.Change, now time.Time) (string, error) {
	var key string
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		c.ID, c.Occurrence, c.Cancelled = 0, "", false
		p, err := calendar.Check(ctx, tx, set.Calendar, "", c, today(now))
		if err != nil {
			return err
		}
		if err := p.Err(); err != nil {
			return err
		}
		id, err := calendar.Save(ctx, tx, c, a.By, now)
		if err != nil {
			return err
		}
		key = calendar.AddedKey(id)
		o, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		if err := reconcile(ctx, tx, a, []string{key}, false, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Calendar, id, describe(o), "add",
			audit.Diff(occasionFields(calendar.Occasion{}, o)[1:]...), now)
	})
	return key, err
}

// RemoveService removes an added occasion and its services; removing a
// published one needs confirm (CAL-5).
func RemoveService(ctx context.Context, d *sql.DB, a Actor, key string, confirm bool, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		o, err := calendar.Find(ctx, tx, set.Calendar, key)
		if err != nil {
			return err
		}
		if o.Kind != calendar.KindAdded {
			return errors.New("admin: only an added service can be removed; cancel a rule service instead")
		}
		if _, err := flow.Adopt(ctx, tx, o); err != nil {
			return err
		}
		if err := calendar.Remove(ctx, tx, o.ChangeID); err != nil {
			return err
		}
		if err := reconcile(ctx, tx, a, []string{key}, confirm, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Calendar, o.ChangeID, describe(o), "remove",
			audit.Diff(occasionFields(o, calendar.Occasion{})[1:]...), now)
	})
}
