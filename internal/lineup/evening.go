package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/rotation"
)

// EveningFill is what building an evening lineup did (EVE-2, EVE-3).
type EveningFill struct {
	Entered bool         // the preacher and TEs present had been entered
	TEs     []evening.TE // TEs placed on Lakeside
	Extra   []evening.TE // TEs present beyond the three Lakeside spots (EVE-9)
	Chosen  bool         // the administrator chose which of them stands down (EVE-9)
	Picked  []int64      // REs picked from the rotation, in the order picked
	Short   int          // RE spots left open: not enough REs available
}

// GenerateEveningTx creates an evening service on date starting at start
// (HH:MM), for a calendar occasion ("" for none), and fills it
// (fillEvening). It refuses a date that already has an evening service
// that isn't cancelled (ErrServiceExists).
func GenerateEveningTx(ctx context.Context, tx *sql.Tx, date time.Time, start, occasion string) (Service, EveningFill, error) {
	if _, err := time.Parse(TimeLayout, start); err != nil || len(start) != 5 {
		return Service{}, EveningFill{}, fmt.Errorf("lineup: start time %q: want HH:MM", start)
	}
	day := date.Format(DateLayout)
	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM services WHERE date = ? AND format = 'evening' AND status <> 'cancelled'`,
		day).Scan(&exists); err != nil {
		return Service{}, EveningFill{}, err
	}
	if exists > 0 {
		return Service{}, EveningFill{}, fmt.Errorf("%w: evening %s", ErrServiceExists, day)
	}
	var occ any
	if occasion != "" {
		occ = occasion
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO services (date, start_time, format, service_no, deacon_team, occasion)
		VALUES (?, ?, 'evening', 1, ?, ?)`, day, start, DeaconTeam(date), occ)
	if err != nil {
		return Service{}, EveningFill{}, err
	}
	sid, _ := res.LastInsertId()
	s, err := GetService(ctx, tx, sid)
	if err != nil {
		return s, EveningFill{}, err
	}
	f, err := fillEvening(ctx, tx, s, ActorSystem)
	return s, f, err
}

// fillEvening adds the six evening positions to a new or emptied
// evening service (EVE-2, EVE-3). With the preacher and TEs entered, the
// TEs serving take Lakeside transept, side and center in turn, confirmed
// by the administrator's entry; the rest go to the next available REs in
// the rotation order, unconfirmed, and any left over start open. With
// nothing entered yet, every position starts open until it is.
func fillEvening(ctx context.Context, tx *sql.Tx, s Service, actor string) (EveningFill, error) {
	var f EveningFill
	ps, err := roster.Positions(ctx, tx, "evening")
	if err != nil {
		return f, err
	}
	byCode := map[string]roster.Position{}
	for _, p := range ps {
		byCode[p.Code] = p
	}
	put := func(code string, officerID int64, state, by string) error {
		p, ok := byCode[code]
		if !ok {
			return fmt.Errorf("lineup: no evening position %s", code)
		}
		var who any
		if officerID != 0 {
			who = officerID
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
			VALUES (?, ?, ?, ?, ?)`, s.ID, p.ID, who, state, by)
		if err != nil {
			return fmt.Errorf("evening %s: %w", code, err)
		}
		aid, _ := res.LastInsertId()
		return recordEvent(ctx, tx, aid, "", state, officerID, by)
	}

	e, err := evening.Get(ctx, tx, s.Occasion)
	if errors.Is(err, evening.ErrNotEntered) || s.Occasion == "" {
		for _, p := range ps {
			if err := put(p.Code, 0, Open, actor); err != nil {
				return f, err
			}
		}
		return f, nil
	}
	if err != nil {
		return f, err
	}
	f.Entered = true
	f.TEs, f.Extra = e.Serving()
	f.Chosen = e.Chosen()
	teCodes, reCodes := evening.Spots(len(f.TEs))
	for i, t := range f.TEs {
		if err := put(teCodes[i], t.ID, Confirmed, e.EnteredBy); err != nil {
			return f, err
		}
	}
	f.Picked, err = rotation.Picks(ctx, tx, s.Date, s.StartTime, s.ID, len(reCodes))
	if err != nil {
		return f, err
	}
	for i, code := range reCodes {
		if i < len(f.Picked) {
			err = put(code, f.Picked[i], Assigned, actor)
		} else {
			f.Short++
			err = put(code, 0, Open, actor)
		}
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

// RepickEvening builds a draft evening lineup again: from the entry, the
// rotation order and unavailability as they now stand (EVE-3). Nobody
// has been told of a draft, so nothing is sent.
func RepickEvening(ctx context.Context, tx *sql.Tx, serviceID int64, actor string) (EveningFill, error) {
	s, err := GetService(ctx, tx, serviceID)
	if err != nil {
		return EveningFill{}, err
	}
	if s.Status != Draft || s.Format != "evening" {
		return EveningFill{}, fmt.Errorf("%w: service %d is %s %s", ErrNotDraft, s.ID, s.Format, s.Status)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM assignments WHERE service_id = ?`, s.ID); err != nil {
		return EveningFill{}, err
	}
	return fillEvening(ctx, tx, s, actor)
}

// EveningDrafts returns the draft evening services from a date on, by
// date and time.
func EveningDrafts(ctx context.Context, q roster.Querier, fromDay string) ([]Service, error) {
	return listServices(ctx, q, serviceCols+` WHERE status = 'draft' AND format = 'evening' AND date >= ?
		ORDER BY date, start_time`, fromDay)
}
