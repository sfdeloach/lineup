package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) place(t *testing.T, a lineup.Assignment, who int64, at time.Time) (flow.Override, error) {
	t.Helper()
	var ov flow.Override
	err := f.inTx(t, func(tx *sql.Tx) (err error) {
		ov, err = flow.Place(context.Background(), tx, a.ID, who, "admin-ui", at)
		return err
	})
	return ov, err
}

func (f fx) remove(t *testing.T, a lineup.Assignment, with int64, at time.Time) (flow.Override, error) {
	t.Helper()
	var ov flow.Override
	err := f.inTx(t, func(tx *sql.Tx) (err error) {
		ov, err = flow.Remove(context.Background(), tx, a.ID, with, "admin-ui", at)
		return err
	})
	return ov, err
}

// GEN-6: changing a morning draft tells nobody.
func TestOverrideDraft(t *testing.T) {
	f := newFx(t)
	w7 := f.at(t, 0, "W7")
	ov, err := f.remove(t, w7, 0, now)
	if err != nil || !strings.Contains(strings.Join(ov.Lines, " "), "Nobody is told") {
		t.Fatalf("remove: %+v, %v", ov, err)
	}
	norris := f.officerID(t, "Deacon Norris")
	if _, err := f.place(t, w7, norris, now); err != nil {
		t.Fatal(err)
	}
	if a := f.state(t, w7); a.OfficerID != norris || a.State != lineup.Assigned {
		t.Errorf("W7 = %+v", a)
	}
	if its := f.allItems(t); len(its) != 0 {
		t.Errorf("queued %v", its)
	}
	if err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.ConfirmFor(context.Background(), tx, w7.ID, "admin-ui", now)
		return err
	}); !errors.Is(err, flow.ErrNotPublished) {
		t.Errorf("confirm in a draft: %v", err)
	}
}

func (f fx) allItems(t *testing.T) []string {
	t.Helper()
	rows, err := f.d.Query(`SELECT kind FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out = append(out, k)
	}
	return out
}

// GEN-6, NOT-4, ACC-5: removing a man from a published lineup before the
// deadline tells him (no links), stops his links, and offers the
// position in tiers, never to him. STB-7: a standby man moved into it
// leaves standby, the offers stop, and he gets NOT-1; a late claimer
// finds it filled.
func TestOverrideRemoveThenMoveFromStandby(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w7 := f.at(t, 0, "W7")
	man := w7.OfficerID
	link := f.link(t, w7, token.Confirm)
	lane := f.officerID(t, "Deacon Lane")
	if lane == man {
		t.Fatal("Lane holds W7 in the seed")
	}
	f.inTx(t, func(tx *sql.Tx) error { return standby.Join(ctx, tx, f.services[0].ID, lane, now) })

	ov, err := f.remove(t, w7, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Late || !strings.Contains(strings.Join(ov.Lines, " "), "offered to standby") {
		t.Errorf("override = %+v", ov)
	}
	if rs := f.items(t, notice.KindRemoved); len(rs) != 1 || rs[0].To != person.OfficerRef(man) {
		t.Errorf("removed notices: %+v", rs)
	}
	if _, err := flow.Apply(ctx, f.d, link, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("his link: %v, want revoked", err)
	}
	offers := f.items(t, notice.KindOffer)
	if len(offers) != 1 || offers[0].To != person.OfficerRef(lane) {
		t.Errorf("offers: %+v", offers)
	}
	o, ok, _ := offer.OpenFor(ctx, f.d, w7.ID)
	if !ok || o.ReleasedBy != man {
		t.Fatalf("opening: %+v %v", o, ok)
	}

	// STB-7: move Lane in.
	if _, err := f.place(t, w7, lane, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if a := f.state(t, w7); a.OfficerID != lane || a.State != lineup.Assigned {
		t.Errorf("W7 = %+v", a)
	}
	if on, _ := standby.On(ctx, f.d, f.services[0].ID, lane); on {
		t.Error("still on standby")
	}
	if _, ok, _ := offer.OpenFor(ctx, f.d, w7.ID); ok {
		t.Error("still being offered")
	}
	if as := f.items(t, notice.KindAssigned); len(as) != 1 || as[0].To != person.OfficerRef(lane) {
		t.Errorf("assigned notices: %+v", as)
	}
	err = f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.Claim(ctx, tx, w7.ID, f.officerID(t, "Deacon Norris"), 0, now.Add(2*time.Minute))
		return err
	})
	if !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("late claim: %v, want filled", err)
	}

	// Marking him confirmed on his behalf sends nothing more.
	n := len(f.allItems(t))
	if err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.ConfirmFor(ctx, tx, w7.ID, "admin-ui", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if a := f.state(t, w7); a.State != lineup.Confirmed || a.UpdatedBy != "admin-ui" {
		t.Errorf("W7 = %+v", a)
	}
	if len(f.allItems(t)) != n {
		t.Error("confirming on his behalf sent something")
	}
}

// GEN-6: a replacement takes the position directly, with no offers; the
// man removed is told.
func TestOverrideReplace(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	l3 := f.at(t, 0, "L3")
	norris := f.officerID(t, "Deacon Norris")
	ov, err := f.remove(t, l3, norris, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Lines) != 2 || !strings.Contains(ov.Lines[1], "Deacon Norris is placed") {
		t.Errorf("lines: %q", ov.Lines)
	}
	if a := f.state(t, l3); a.OfficerID != norris {
		t.Errorf("L3 = %+v", a)
	}
	if os, _ := offer.ForService(ctx, f.d, f.services[0].ID); len(os) != 0 {
		t.Errorf("openings: %+v", os)
	}
	if len(f.items(t, notice.KindRemoved)) != 1 || len(f.items(t, notice.KindAssigned)) != 1 {
		t.Errorf("queued: %v", f.allItems(t))
	}
	// An ineligible replacement leaves the man in place (rolled back).
	before := f.state(t, f.at(t, 0, "L4"))
	if _, err := f.remove(t, before, f.officerID(t, "Pastor Allen"), now); !errors.Is(err, lineup.ErrNotEligible) {
		t.Errorf("pastor replacement: %v", err)
	}
	if a := f.state(t, before); a.OfficerID != before.OfficerID {
		t.Error("removed despite a refused replacement")
	}
}

// REC-1, CRC-7: after the deadline a removal isn't offered, and the
// day-of lead gets one email listing the change. Nothing changes once
// the service has started.
func TestOverrideAfterDeadline(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	w8 := f.at(t, 0, "W8")
	late := deadline.Add(time.Hour)
	ov, err := f.remove(t, w8, 0, late)
	if err != nil {
		t.Fatal(err)
	}
	if !ov.Late || ov.Lead == "" || !strings.Contains(strings.Join(ov.Lines, " "), "isn't offered") {
		t.Errorf("override = %+v", ov)
	}
	if len(f.items(t, notice.KindOffer)) != 0 {
		t.Error("offered after the deadline")
	}
	ch := f.items(t, notice.KindEveningChanged)
	if len(ch) != 1 || !strings.Contains(string(ch[0].Payload), "Wayside 8 (W8): "+w8.Name+" no longer serves.") ||
		!strings.Contains(string(ch[0].Payload), "(W8): It is open.") || strings.Contains(string(ch[0].Payload), "emailed") {
		t.Errorf("lead notices: %s", ch[0].Payload)
	}
	starts, _ := f.services[0].StartsAt()
	if _, err := f.place(t, w8, f.officerID(t, "Deacon Norris"), starts); !errors.Is(err, flow.ErrStarted) {
		t.Errorf("after the start: %v", err)
	}
}

// EVE-10, EVE-4, EVE-7: an elder placed by hand in a published evening
// lineup doesn't change the rotation order; the elder replaced keeps his
// place; and a pastor added later still drops whoever holds the spot.
func TestOverrideEveningPick(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	order := rotationOrder(t, d)
	ls := byCode(t, d, s)["LS"]
	pick := order[len(order)-1] // the last in the order, not serving
	f := fx{d: d}
	at := eastern("2027-01-08 10:00")
	ov, err := f.remove(t, ls, pick, at)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ov.Lines[0], "keeps his place") {
		t.Errorf("lines: %q", ov.Lines)
	}
	if !slices.Equal(rotationOrder(t, d), order) {
		t.Error("the order moved")
	}
	if got := byCode(t, d, s)["LS"]; got.OfficerID != pick {
		t.Fatalf("LS = %+v", got)
	}
	err = f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.Remove(ctx, tx, byCode(t, d, s)["LT"].ID, 0, "admin-ui", at)
		return err
	})
	if !errors.Is(err, lineup.ErrPastorSpot) {
		t.Errorf("pastor's spot: %v", err)
	}
	sent(t, d)
	r, err := enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen", "Pastor Brooks"), eastern("2027-01-09 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if drops := r.Changed.Change.Of(lineup.SpotDrop); len(drops) != 1 || drops[0].From.ID != pick {
		t.Errorf("drops = %+v", drops)
	}
}
