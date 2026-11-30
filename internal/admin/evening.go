package admin

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/settings"
)

// ErrNotEvening is returned when entering a preacher for an occasion
// that isn't an evening service.
var ErrNotEvening = fmt.Errorf("admin: not an evening service")

// SaveEvening saves an evening service's preacher and TEs present
// (EVE-1) and carries it out (flow.EnterEvening: the draft is picked
// again, and a held lineup is published), with its audit entry (ACC-8).
// A refused entry comes back as a *check.Error; a published lineup as
// flow.ErrEveningPublished; an unknown occasion as calendar.ErrNotFound.
func SaveEvening(ctx context.Context, d *sql.DB, a Actor, e evening.Entry, now time.Time) (flow.Entered, error) {
	var r flow.Entered
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		set, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		o, err := calendar.Find(ctx, tx, set.Calendar, e.Occasion)
		if err != nil {
			return err
		}
		if o.Format != calendar.Evening || o.Source == calendar.Cancelled {
			return ErrNotEvening
		}
		if r, err = flow.EnterEvening(ctx, tx, e, a.By, now); err != nil {
			return err
		}
		detail := fmt.Sprintf("preacher: %s; TEs present: %s", r.Entry.Preacher(), evening.Names(r.Entry.TEs))
		switch {
		case r.Frozen:
			detail += "; held lineup published and frozen"
		case r.Published:
			detail += "; held lineup published"
		case r.Service.ID != 0:
			detail += "; draft picked again"
		}
		return a.record(ctx, tx, audit.Evening, 0, occasionName(o), "enter preacher and TEs", detail, now)
	})
	return r, err
}

func occasionName(o calendar.Occasion) string {
	d, err := lineup.ParseDate(o.Date)
	if err != nil {
		return o.Name()
	}
	return o.Name() + ", " + d.Format("Mon Jan 2, 2006")
}

// SaveRotation moves the active REs to the places entered (EVE-5,
// EVE-10; see rotation.SetOrder) and picks the draft evening lineups
// again from the new order, with its audit entry (ACC-8). Refused places
// come back as a *check.Error. It returns the drafts picked again.
func SaveRotation(ctx context.Context, d *sql.DB, a Actor, places map[int64]string, now time.Time) ([]lineup.Service, error) {
	var redone []lineup.Service
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		before, after, err := rotation.SetOrder(ctx, tx, places)
		if err != nil {
			return err
		}
		if redone, err = flow.RepickEveningDrafts(ctx, tx, today(now), "", a.By, now); err != nil {
			return err
		}
		if sameOrder(before, after) {
			return nil // nothing changed: nothing to log
		}
		names := make([]string, len(after))
		for i, m := range after {
			names[i] = fmt.Sprintf("%d %s", m.Place, m.Name)
		}
		return a.record(ctx, tx, audit.Rotation, 0, "Evening rotation order", "set order",
			strings.Join(names, ", ")+fmt.Sprintf("; %d draft %s picked again", len(redone), plural(len(redone), "lineup", "lineups")), now)
	})
	return redone, err
}

func sameOrder(a, b []rotation.Member) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].OfficerID != b[i].OfficerID {
			return false
		}
	}
	return true
}
