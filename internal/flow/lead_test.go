package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// leadMove is a change from the day-of view. The seed's default day-of
// lead is Elder Able.
func (f fx) leadMove(t *testing.T, a lineup.Assignment, who int64, actor string, at time.Time) (flow.Override, error) {
	t.Helper()
	var ov flow.Override
	err := f.inTx(t, func(tx *sql.Tx) (err error) {
		ov, err = flow.LeadMove(context.Background(), tx, a.ID, who, actor, at)
		return err
	})
	return ov, err
}

func (f fx) leadActor(t *testing.T) string {
	return lineup.OfficerActor(f.officerID(t, "Elder Able"))
}

func (f fx) history(t *testing.T, a lineup.Assignment) []lineup.Event {
	t.Helper()
	h, err := lineup.History(context.Background(), f.d, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// DAY-3: outside the window (before the deadline, after the service day)
// nothing changes.
func TestLeadMoveWindow(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	w8 := f.at(t, 0, "W8")
	norris := f.officerID(t, "Deacon Norris")
	for _, at := range []time.Time{deadline.Add(-time.Minute), time.Date(2027, 1, 4, 0, 0, 0, 0, lineup.Zone)} {
		if _, err := f.leadMove(t, w8, norris, f.leadActor(t), at); !errors.Is(err, flow.ErrNotOpen) {
			t.Errorf("at %v: err = %v, want ErrNotOpen", at, err)
		}
	}
	if got := f.state(t, w8); got.OfficerID != w8.OfficerID {
		t.Errorf("W8 changed: %+v", got)
	}
}

// DAY-3 before the service day: an override as the administrator's, the
// men emailed, but the lead isn't emailed his own change.
func TestLeadMoveBeforeTheDay(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	w8 := f.at(t, 0, "W8")
	norris := f.officerID(t, "Deacon Norris")
	at := deadline.Add(time.Hour)
	ov, err := f.leadMove(t, w8, norris, f.leadActor(t), at)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Day || ov.Removed != w8.Name {
		t.Errorf("override = %+v", ov)
	}
	if got := f.state(t, w8); got.OfficerID != norris || got.State != lineup.Assigned {
		t.Errorf("W8 = %+v", got)
	}
	if n := len(f.items(t, notice.KindRemoved)); n != 1 {
		t.Errorf("removed notices = %d", n)
	}
	if n := len(f.items(t, notice.KindAssigned)); n != 1 {
		t.Errorf("placed notices = %d", n)
	}
	if n := len(f.items(t, notice.KindEveningChanged)); n != 0 {
		t.Errorf("the lead was emailed his own change (%d)", n)
	}
	// The same change by the administrator tells the lead.
	w7 := f.at(t, 0, "W7")
	if _, err := f.leadMove(t, w7, 0, "staff:1", at); err != nil {
		t.Fatal(err)
	}
	if n := len(f.items(t, notice.KindEveningChanged)); n != 1 {
		t.Errorf("lead notices after the administrator's change = %d", n)
	}
	h := f.history(t, w8)
	if last := h[len(h)-1]; last.Actor != f.leadActor(t) {
		t.Errorf("history actor = %q", last.Actor)
	}
}

// DAY-3, STB-7 on the service day: nobody is emailed, a standby man put
// in is placed confirmed, checked in and off the list, the man taken out
// loses his links; it works after the service starts. No swaps; an
// unchanged move and a deacon in the evening are refused.
func TestLeadMoveOnTheDay(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	s := f.services[0]
	lane := f.officerID(t, "Deacon Lane")
	if err := f.inTx(t, func(tx *sql.Tx) error {
		return standby.Join(ctx, tx, s.ID, lane, now)
	}); err != nil {
		t.Fatal(err)
	}
	w8 := f.at(t, 0, "W8")
	link := f.link(t, w8, token.Release)
	before := len(f.allItems(t))
	at := time.Date(2027, 1, 3, 10, 15, 0, 0, lineup.Zone) // after the 9:30 start
	ov, err := f.leadMove(t, w8, lane, f.leadActor(t), at)
	if err != nil {
		t.Fatal(err)
	}
	if !ov.Day || ov.Removed != w8.Name {
		t.Errorf("override = %+v", ov)
	}
	if got := f.state(t, w8); got.OfficerID != lane || got.State != lineup.Confirmed {
		t.Errorf("W8 = %+v", got)
	}
	if n := len(f.allItems(t)); n != before {
		t.Errorf("queued %d messages on the day", n-before)
	}
	if on, _ := standby.On(ctx, f.d, s.ID, lane); on {
		t.Error("still on standby")
	}
	if here, _ := checkin.ForService(ctx, f.d, s.ID); !here[lane] {
		t.Error("not checked in")
	}
	if _, err := token.Lookup(ctx, f.d, link, at); err == nil {
		t.Error("the man taken out still has a working link")
	}
	h := f.history(t, w8)
	if len(h) < 3 || h[len(h)-1].To != lineup.Confirmed || h[len(h)-1].Actor != f.leadActor(t) {
		t.Errorf("history = %+v", h)
	}

	// No swaps: a man serving elsewhere in the service is refused.
	w7 := f.at(t, 0, "W7")
	if _, err := f.leadMove(t, w7, lane, f.leadActor(t), at); !errors.Is(err, lineup.ErrAlreadyServing) {
		t.Errorf("swap: err = %v", err)
	}
	if _, err := f.leadMove(t, w8, lane, f.leadActor(t), at); !errors.Is(err, flow.ErrNoChange) {
		t.Errorf("unchanged: err = %v", err)
	}
	// Leaving a position empty.
	if _, err := f.leadMove(t, w7, 0, f.leadActor(t), at); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, w7); got.State != lineup.Open {
		t.Errorf("W7 = %+v", got)
	}
	if _, err := f.leadMove(t, w7, 0, f.leadActor(t), at); !errors.Is(err, flow.ErrNoChange) {
		t.Errorf("empty again: err = %v", err)
	}
	if n := len(f.allItems(t)); n != before {
		t.Errorf("queued %d messages on the day", n-before)
	}
}

// ACC-2, EVE-12: the lead can't put a deacon in an evening position;
// an elder he can.
func TestLeadMoveEveningDeacon(t *testing.T) {
	f := newFx(t)
	r, err := f.d.Exec(`INSERT INTO services (date, start_time, format, service_no, deacon_team, status)
		VALUES ('2027-01-17', '18:00', 'evening', 1, 'A', 'published')`)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := r.LastInsertId()
	if _, err := f.d.Exec(`INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
		SELECT ?, id, NULL, 'open', 'test' FROM positions WHERE code = 'WT'`, sid); err != nil {
		t.Fatal(err)
	}
	var aid int64
	f.d.QueryRow(`SELECT id FROM assignments WHERE service_id = ?`, sid).Scan(&aid)
	a := lineup.Assignment{ID: aid}
	at := time.Date(2027, 1, 17, 17, 0, 0, 0, lineup.Zone)
	if _, err := f.leadMove(t, a, f.officerID(t, "Deacon Norris"), f.leadActor(t), at); !errors.Is(err, lineup.ErrNotEligible) {
		t.Errorf("deacon in the evening: err = %v", err)
	}
	if _, err := f.leadMove(t, a, f.officerID(t, "Elder Lowell"), f.leadActor(t), at); err != nil {
		t.Errorf("elder in the evening: %v", err)
	}
}
