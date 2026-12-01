package lineup_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// GEN-6: the administrator removes a man from a morning draft, and places
// another; each change is in the position's history with the actor
// (CRC-1, CRC-12). Who may be placed follows OFF-2, OFF-4, OFF-5, OFF-7.
func TestPlaceRemoveMorning(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	s := generate(t, d, "2027-01-03")[0]
	l1 := at(t, d, s, "L1")
	if l1.OfficerID == 0 {
		t.Fatal("L1 open in the seed")
	}
	var was lineup.Assignment
	if err := inTx(t, d, func(tx *sql.Tx) (err error) {
		was, err = lineup.Remove(ctx, tx, l1.ID, "admin-ui")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if was.OfficerID != l1.OfficerID {
		t.Errorf("removed %+v", was)
	}
	if a := at(t, d, s, "L1"); a.State != lineup.Open || a.OfficerID != 0 || a.UpdatedBy != "admin-ui" {
		t.Errorf("after remove: %+v", a)
	}
	err := inTx(t, d, func(tx *sql.Tx) error { _, err := lineup.Remove(ctx, tx, l1.ID, "admin-ui"); return err })
	if !errors.Is(err, lineup.ErrBadState) {
		t.Errorf("remove open: %v", err)
	}

	place := func(who int64) (lineup.Assignment, error) {
		var a lineup.Assignment
		err := inTx(t, d, func(tx *sql.Tx) (err error) {
			a, err = lineup.Place(ctx, tx, l1.ID, who, "admin-ui")
			return err
		})
		return a, err
	}
	if _, err := place(id(t, d, "Pastor Allen")); !errors.Is(err, lineup.ErrNotEligible) {
		t.Errorf("a TE: %v", err)
	}
	if _, err := place(at(t, d, s, "L2").OfficerID); !errors.Is(err, lineup.ErrAlreadyServing) {
		t.Errorf("already serving: %v", err)
	}
	reed := id(t, d, "Deacon Reed")
	d.Exec(`UPDATE officers SET active = 0 WHERE id = ?`, reed)
	if _, err := place(reed); !errors.Is(err, lineup.ErrNotEligible) {
		t.Errorf("inactive: %v", err)
	}
	quinn := id(t, d, "Deacon Quinn")
	unavail.Add(ctx, d, unavail.Entry{OfficerID: quinn, From: s.Date, To: s.Date, First: true}, "test", "2027-01-01", time.Now())
	if _, err := place(quinn); !errors.Is(err, unavail.ErrUnavailable) {
		t.Errorf("unavailable: %v", err)
	}
	norris := id(t, d, "Deacon Norris") // off-duty team: may still be placed
	a, err := place(norris)
	if err != nil || a.OfficerID != norris || a.State != lineup.Assigned {
		t.Fatalf("placed: %+v, %v", a, err)
	}
	if _, err := place(id(t, d, "Elder Lowell")); !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("filled: %v", err)
	}

	h, err := lineup.History(ctx, d, l1.ID)
	if err != nil || len(h) != 3 {
		t.Fatalf("history: %+v, %v", h, err)
	}
	if h[0].From != "" || h[1].From != lineup.Assigned || h[1].To != lineup.Open || h[1].OfficerID != l1.OfficerID ||
		h[1].Actor != "admin-ui" || h[2].To != lineup.Assigned || h[2].Name != "Deacon Norris" || h[2].At.IsZero() {
		t.Errorf("history: %+v", h)
	}

	// A cancelled service can't be changed.
	d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, s.ID)
	d.Exec(`UPDATE assignments SET state = 'cancelled' WHERE service_id = ?`, s.ID)
	err = inTx(t, d, func(tx *sql.Tx) error { _, err := lineup.Remove(ctx, tx, l1.ID, "admin-ui"); return err })
	if !errors.Is(err, lineup.ErrServiceCancelled) {
		t.Errorf("cancelled: %v", err)
	}
}

// GEN-6, EVE-10: in a published evening lineup an RE can be removed and
// another placed by hand; a pastor's spot can't, and a draft evening
// lineup isn't changed by hand.
func TestPlaceRemoveEvening(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, entryWith(t, d, 1))
	s, f := generateEvening(t, d)
	wt := byCode(t, d, s)["WT"]
	lt := byCode(t, d, s)["LT"]
	remove := func(aid int64) error {
		return inTx(t, d, func(tx *sql.Tx) error { _, err := lineup.Remove(ctx, tx, aid, "admin-ui"); return err })
	}
	if err := remove(wt.ID); !errors.Is(err, lineup.ErrEveningDraft) {
		t.Errorf("draft: %v", err)
	}
	s = publish(t, d, s)
	if err := remove(lt.ID); !errors.Is(err, lineup.ErrPastorSpot) {
		t.Errorf("pastor: %v", err)
	}
	if err := remove(wt.ID); err != nil {
		t.Fatal(err)
	}
	// Placing an RE outside the rotation's next pick (EVE-10).
	next := order(t, d)[len(f.Picked)+1]
	err := inTx(t, d, func(tx *sql.Tx) error { _, err := lineup.Place(ctx, tx, wt.ID, next, "admin-ui"); return err })
	if err != nil {
		t.Fatal(err)
	}
	if got := byCode(t, d, s)["WT"]; got.OfficerID != next || got.State != lineup.Assigned {
		t.Errorf("WT = %+v", got)
	}
	// A pastor can't be placed by hand.
	ws := byCode(t, d, s)["WS"]
	remove(ws.ID)
	err = inTx(t, d, func(tx *sql.Tx) error {
		_, err := lineup.Place(ctx, tx, ws.ID, id(t, d, "Pastor Brooks"), "admin-ui")
		return err
	})
	if !errors.Is(err, lineup.ErrNotEligible) {
		t.Errorf("pastor placed: %v", err)
	}
}
