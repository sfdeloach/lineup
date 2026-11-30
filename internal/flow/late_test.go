package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/token"
)

// The 2027-01-03 deadline: Friday January 1, 5:00 pm Eastern.
var deadline = time.Date(2027, 1, 1, 17, 0, 0, 0, lineup.Zone)

func (f fx) linkUntilStart(t *testing.T, a lineup.Assignment, action string) string {
	t.Helper()
	s, _ := lineup.GetService(context.Background(), f.d, a.ServiceID)
	starts, _ := s.StartsAt()
	tok, err := token.New(context.Background(), f.d, a.ID, a.OfficerID, action, starts)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f fx) items(t *testing.T, kind string) []outbox.Item {
	t.Helper()
	its, err := outbox.List(context.Background(), f.d)
	if err != nil {
		t.Fatal(err)
	}
	var out []outbox.Item
	for _, it := range its {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	return out
}

// CRC-7: a release after the deadline isn't offered to anyone; it goes
// to each administrator and the day-of lead, and the man releasing is
// shown the lead to phone (the ACC-7 exception).
func TestLateReleaseGoesToAdminAndLead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	baker := f.at(t, 0, "W7")
	link := f.linkUntilStart(t, baker, token.Release)
	v, err := flow.Apply(ctx, f.d, link, deadline.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if os, _ := offer.ForService(ctx, f.d, f.services[0].ID); len(os) != 0 {
		t.Errorf("late release opened offers: %+v", os)
	}
	if len(f.items(t, notice.KindOffer)) != 0 {
		t.Error("late release queued offers")
	}
	to := map[person.Ref]bool{}
	for _, it := range f.items(t, notice.KindLate) {
		to[it.To] = true
	}
	able := person.OfficerRef(f.officerID(t, "Elder Able")) // the seed's lead
	if len(to) != 2 || !to[able] {
		t.Errorf("late-release recipients %v, want the administrator and Elder Able", to)
	}
	if !v.LateRelease || v.CallLead == nil || v.CallLead.Name != "Elder Able" || v.CallLead.Mobile != "+14075550101" {
		t.Errorf("view: late %v, lead %+v", v.LateRelease, v.CallLead)
	}

	// Reopening the used link shows the lead again, until the service
	// starts, and never after.
	if pv, _ := flow.Peek(ctx, f.d, link, deadline.Add(2*time.Hour)); pv.CallLead == nil {
		t.Error("reopened link: no lead")
	}
	starts, _ := f.services[0].StartsAt()
	if pv, _ := flow.Peek(ctx, f.d, link, starts); pv.CallLead != nil {
		t.Error("lead shown after the service started")
	}
}

// CRC-7: when the lead himself releases late, only the administrator is
// told, and no number is shown.
func TestLateReleaseByLead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	l1 := f.at(t, 0, "L1") // Elder Able, the lead
	v, err := flow.Apply(ctx, f.d, f.linkUntilStart(t, l1, token.Release), deadline.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	its := f.items(t, notice.KindLate)
	if len(its) != 1 || its[0].To.Kind != person.Staff {
		t.Errorf("late-release items %+v, want the administrator only", its)
	}
	if !v.LateRelease || v.CallLead != nil {
		t.Errorf("view: late %v, lead %+v", v.LateRelease, v.CallLead)
	}
}

// A release before the deadline shows no number (ACC-7).
func TestEarlyReleaseShowsNoLead(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	v, err := flow.Apply(context.Background(), f.d, f.linkUntilStart(t, f.at(t, 0, "W7"), token.Release), now)
	if err != nil {
		t.Fatal(err)
	}
	if v.LateRelease || v.CallLead != nil || len(f.items(t, notice.KindLate)) != 0 {
		t.Errorf("early release: late %v, lead %+v", v.LateRelease, v.CallLead)
	}
}

// REC-1: after the freeze a man can still confirm his own position, but
// nobody can claim.
func TestAfterFreeze(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	if _, err := f.d.Exec(`UPDATE services SET frozen_at = '2027-01-01T22:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Apply(ctx, f.d, f.linkUntilStart(t, f.at(t, 0, "L2"), token.Confirm), deadline.Add(time.Hour)); err != nil {
		t.Errorf("confirm after the freeze: %v", err)
	}
	w10 := f.at(t, 1, "W10")
	err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.Claim(ctx, tx, w10.ID, f.officerID(t, "Deacon Norris"), 0, now) // frozen early, by hand
		return err
	})
	if !errors.Is(err, lineup.ErrFrozen) {
		t.Errorf("claim after the freeze: err = %v, want ErrFrozen", err)
	}
}
