package flow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// unavailable stores an entry for name and carries it out, as the
// administrator's screen does.
func (f fx) unavailable(t *testing.T, name string, e unavail.Entry, at time.Time) (flow.Unavailability, unavail.Entry) {
	t.Helper()
	var u flow.Unavailability
	e.OfficerID = f.officerID(t, name)
	err := f.inTx(t, func(tx *sql.Tx) error {
		var err error
		if e, err = unavail.Add(context.Background(), tx, e, "admin-ui", "2026-12-01", at); err != nil {
			return err
		}
		u, err = flow.ApplyUnavailable(context.Background(), tx, e, "admin-ui", at)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return u, e
}

func (f fx) joinStandby(t *testing.T, service int, name string) {
	t.Helper()
	if err := f.inTx(t, func(tx *sql.Tx) error {
		return standby.Join(context.Background(), tx, f.services[service].ID, f.officerID(t, name), now)
	}); err != nil {
		t.Fatal(err)
	}
}

// OFF-8, CRC-3, ACC-5: before the deadline, marking Elder Able
// unavailable for the 1st service releases his L1 there through the
// normal process, standby first; his 2nd-service position stays. Deacon
// Norris leaves the 1st service's standby list only. Links for covered
// services stop working, and each man gets one email.
func TestUnavailableBeforeDeadline(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	f.joinStandby(t, 0, "Deacon Norris")
	f.joinStandby(t, 1, "Deacon Norris")
	f.joinStandby(t, 0, "Deacon Oakley")
	l1, l1b := f.at(t, 0, "L1"), f.at(t, 1, "L1")
	confirm1, confirm2 := f.link(t, l1, token.Confirm), f.link(t, l1b, token.Confirm)
	jan3 := unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true}

	p, err := flow.PreviewUnavailable(ctx, f.d, unavail.Entry{OfficerID: l1.OfficerID, From: jan3.From, To: jan3.To, First: true}, now)
	if err != nil || len(p.Released) != 1 || p.Released[0].How != flow.HowOffered || !p.NeedsConfirm() {
		t.Fatalf("preview = %+v, %v", p, err)
	}
	if f.at(t, 0, "L1").State != lineup.Assigned {
		t.Fatal("preview changed the lineup")
	}

	u, _ := f.unavailable(t, "Elder Able", jan3, now)
	if len(u.Released) != 1 || u.Links != 1 || !u.Told || u.Summary() != "0 draft positions opened, 1 position released, 0 standby lists left" {
		t.Errorf("Unavailability = %+v (%s)", u, u.Summary())
	}
	if a := f.at(t, 0, "L1"); a.State != lineup.Open {
		t.Errorf("1st service L1 is %s", a.State)
	}
	if a := f.at(t, 1, "L1"); a.State != lineup.Assigned || a.OfficerID != l1.OfficerID {
		t.Errorf("2nd service L1 = %s %q", a.State, a.Name)
	}
	o, ok, _ := offer.OpenFor(ctx, f.d, l1.ID)
	if !ok || o.Tier != offer.Standby || o.ReleasedBy != l1.OfficerID {
		t.Fatalf("opening = %+v, %v", o, ok)
	}
	if _, err := flow.Apply(ctx, f.d, confirm1, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("1st-service confirm link: err = %v, want ErrRevoked", err)
	}
	if _, err := flow.Apply(ctx, f.d, confirm2, now); err != nil {
		t.Errorf("2nd-service confirm link: %v", err)
	}

	// Norris was offered L1 from standby; marking him unavailable for the
	// 1st service takes him off that list and voids his claim link.
	var claimLink string
	if err := f.inTx(t, func(tx *sql.Tx) error {
		var err error
		claimLink, err = token.New(ctx, tx, l1.ID, f.officerID(t, "Deacon Norris"), token.Claim, now.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	u, _ = f.unavailable(t, "Deacon Norris", unavail.Entry{From: "2027-01-01", To: "2027-01-10", First: true}, now)
	if len(u.Standby) != 1 || u.Standby[0].ID != f.services[0].ID || len(u.Released) != 0 || !u.Told || u.Links != 1 {
		t.Errorf("Norris: %+v", u)
	}
	for i, want := range []bool{false, true} {
		on, _ := standby.On(ctx, f.d, f.services[i].ID, f.officerID(t, "Deacon Norris"))
		if on != want {
			t.Errorf("Norris on service %d standby = %v", i+1, on)
		}
	}
	if _, err := flow.Apply(ctx, f.d, claimLink, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("Norris's claim link: err = %v", err)
	}

	got := map[person.Ref]notice.Payload{}
	for _, it := range f.items(t, notice.KindUnavailable) {
		var p notice.Payload
		json.Unmarshal(it.Payload, &p)
		got[it.To] = p
	}
	able, norris := person.OfficerRef(l1.OfficerID), person.OfficerRef(f.officerID(t, "Deacon Norris"))
	if len(got) != 2 || len(got[able].Released) != 1 || got[able].Released[0] != l1.ID ||
		len(got[norris].LeftStandby) != 1 || got[able].AwayDates != "Sun Jan 3, 2027" {
		t.Errorf("unavailable notices = %+v", got)
	}
}

// OFF-8, CRC-7: after the deadline the position isn't offered; the
// administrators and the day-of lead are told he was marked unavailable.
func TestUnavailableAfterDeadline(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	u, _ := f.unavailable(t, "Deacon Baker", unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true},
		deadline.Add(time.Hour))
	if len(u.Released) != 1 || u.Released[0].How != flow.HowLate || u.Released[0].Position != "W7" {
		t.Fatalf("Released = %+v", u.Released)
	}
	if _, ok, _ := offer.OpenFor(ctx, f.d, f.at(t, 0, "W7").ID); ok {
		t.Error("offered after the deadline")
	}
	late := f.items(t, notice.KindLate)
	if len(late) == 0 {
		t.Fatal("nobody was told")
	}
	for _, it := range late {
		var p notice.Payload
		json.Unmarshal(it.Payload, &p)
		if !p.Unavailable || p.Deactivated {
			t.Errorf("late notice: %s", it.Payload)
		}
	}
	if len(f.items(t, notice.KindUnavailable)) != 1 {
		t.Error("Baker wasn't told")
	}
}

// GEN-2: in a draft his position just opens and nobody is told; removing
// the entry puts him back.
func TestUnavailableDraftAndRestore(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	u, e := f.unavailable(t, "Elder Able", unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true, Second: true}, now)
	if u.Drafts() != 2 || u.NeedsConfirm() || u.Told || len(f.items(t, notice.KindUnavailable)) != 0 {
		t.Errorf("draft: %+v", u)
	}
	for i := range f.services {
		if a := f.at(t, i, "L1"); a.State != lineup.Open {
			t.Errorf("service %d L1 is %s", i+1, a.State)
		}
	}
	var back []flow.Restored
	if err := f.inTx(t, func(tx *sql.Tx) error {
		if err := unavail.Remove(ctx, tx, e.ID); err != nil {
			return err
		}
		var err error
		back, err = flow.RestoreUnavailable(ctx, tx, e, "admin-ui", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(back) != 2 || back[0].Position != "L1" {
		t.Errorf("restored %+v", back)
	}
	if a := f.at(t, 1, "L1"); a.State != lineup.Assigned || a.Name != "Elder Able" {
		t.Errorf("2nd service L1 = %s %q", a.State, a.Name)
	}
}

// A service that has started is left as it was.
func TestUnavailableLeavesStartedService(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	between := time.Date(2027, 1, 3, 10, 0, 0, 0, lineup.Zone) // after 9:30, before 11:00
	u, _ := f.unavailable(t, "Elder Able", unavail.Entry{From: "2027-01-03", To: "2027-01-03", First: true, Second: true}, between)
	if len(u.Released) != 1 || u.Released[0].Service.ServiceNo != 2 {
		t.Errorf("Released = %+v", u.Released)
	}
	if a := f.at(t, 0, "L1"); a.State != lineup.Assigned {
		t.Errorf("started service's L1 is %s", a.State)
	}
}

// OFF-7: unavailability expires on its own; the sweep deletes it the day
// after it ends.
func TestSweepPrunesEndedUnavailability(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.unavailable(t, "Elder Able", unavail.Entry{From: "2027-01-03", To: "2027-01-03", Evening: true}, now)
	sweep := flow.Sweep(f.d, nil)
	for _, c := range []struct {
		at   time.Time
		left int
	}{
		{time.Date(2027, 1, 3, 23, 59, 0, 0, lineup.Zone), 1},
		{time.Date(2027, 1, 4, 0, 1, 0, 0, lineup.Zone), 0},
	} {
		if err := sweep(ctx, c.at); err != nil {
			t.Fatal(err)
		}
		if es, _ := unavail.List(ctx, f.d, 0, "2026-01-01"); len(es) != c.left {
			t.Errorf("at %v: %d entries left", c.at, len(es))
		}
	}
}
