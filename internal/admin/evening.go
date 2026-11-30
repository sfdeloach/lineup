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

// EveningNeedsConfirm is returned, with nothing changed, when a new
// entry would drop, add or open an RE spot in a published evening
// lineup (EVE-7, EVE-8). Save it again with confirm set to go ahead.
type EveningNeedsConfirm struct{ Entered flow.Entered }

func (e *EveningNeedsConfirm) Error() string {
	return fmt.Sprintf("admin: the entry changes %d positions in a published lineup; confirm it",
		len(e.Entered.Changed.Change.Spots))
}

// SaveEvening saves an evening service's preacher and TEs present
// (EVE-1) and carries it out (flow.EnterEvening: the draft is picked
// again, a held lineup is published, a published one is changed), with
// its audit entry (ACC-8). A change to a published lineup that tells
// anyone returns *EveningNeedsConfirm unless confirm is set, and nothing
// changes. A refused entry comes back as a *check.Error; a service that
// has started as flow.ErrEveningStarted; an unknown occasion as
// calendar.ErrNotFound.
func SaveEvening(ctx context.Context, d *sql.DB, a Actor, e evening.Entry, confirm bool, now time.Time) (flow.Entered, error) {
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
		if r.Changed != nil && r.Changed.Change.Told() && !confirm {
			return &EveningNeedsConfirm{Entered: r}
		}
		detail := fmt.Sprintf("preacher: %s; TEs present: %s", r.Entry.Preacher(), evening.Names(r.Entry.TEs))
		switch {
		case r.Changed != nil && len(r.Changed.Lines) > 0:
			// Who moved is kept with the lineup (ACC-8, REC-2), not here.
			detail += fmt.Sprintf("; published lineup changed: %d %s", len(r.Changed.Lines),
				plural(len(r.Changed.Lines), "position", "positions"))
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

// PlaceDeacon puts a deacon in an open position of a published evening
// lineup (EVE-12; see flow.PlaceEveningDeacon). Like every lineup
// change, it is recorded with the lineup (assignment history, CRC-12),
// which is deleted with it (ACC-8, REC-2), not in the audit log. It
// returns the change in words.
func PlaceDeacon(ctx context.Context, d *sql.DB, a Actor, assignmentID, officerID int64, now time.Time) (string, error) {
	var line string
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		_, line, err = flow.PlaceEveningDeacon(ctx, tx, assignmentID, officerID, a.By, now)
		return err
	})
	return line, err
}
