package flow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) deactivate(t *testing.T, name string, at time.Time) (flow.Deactivation, error) {
	t.Helper()
	var dz flow.Deactivation
	err := f.inTx(t, func(tx *sql.Tx) error {
		var err error
		dz, err = flow.DeactivateOfficer(context.Background(), tx, f.officerID(t, name), "admin-ui", at)
		return err
	})
	return dz, err
}

// OFF-3, CRC-3, NOT-8, ACC-5, DAY-1: before the deadline, deactivating
// Elder Able (L1 in both services, the default lead) opens both his
// positions and offers them in tiers, revokes his links, skips what's
// queued for him, clears the default lead and alerts the administrator.
func TestDeactivateBeforeDeadline(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	l1 := f.at(t, 0, "L1")
	confirm := f.link(t, l1, token.Confirm)
	if _, err := notice.EnqueueAssigned(ctx, f.d, l1, now); err != nil {
		t.Fatal(err)
	}

	dz, err := f.deactivate(t, "Elder Able", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dz.Released) != 2 || dz.Released[0].How != flow.HowOffered || !dz.Default || dz.Links != 1 ||
		len(dz.Roster) != 1 || dz.Roster[0] != "home position L1" {
		t.Errorf("Deactivation = %+v", dz)
	}
	if o, _ := officer.Get(ctx, f.d, l1.OfficerID); o.Active {
		t.Error("still active")
	}
	for i := range f.services {
		a := f.at(t, i, "L1")
		if a.State != lineup.Open {
			t.Errorf("service %d L1 is %s", i+1, a.State)
		}
		if _, ok, _ := offer.OpenFor(ctx, f.d, a.ID); !ok {
			t.Errorf("service %d L1 isn't being offered", i+1)
		}
	}
	offers := f.items(t, notice.KindOffer)
	if len(offers) == 0 {
		t.Error("nobody was offered the positions")
	}
	for _, it := range offers {
		if it.To == person.OfficerRef(l1.OfficerID) {
			t.Error("offered his own position back")
		}
	}
	if _, err := flow.Apply(ctx, f.d, confirm, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("his confirm link: err = %v, want ErrRevoked", err)
	}
	if _, err := dayof.Lead(ctx, f.d, f.services[0].ID); !errors.Is(err, dayof.ErrNoLead) {
		t.Errorf("default lead still set: %v", err)
	}
	as, _ := alert.Open(ctx, f.d)
	if len(as) != 1 || as[0].Kind != flow.AlertDeactivated ||
		!strings.Contains(as[0].Message, "Elder Able was deactivated") || !strings.Contains(as[0].Message, "home position L1") ||
		!strings.Contains(as[0].Message, "no default day-of lead") {
		t.Errorf("alerts = %+v", as)
	}
	if strings.Contains(as[0].Message, "@") || strings.Contains(as[0].Message, "+1407") {
		t.Errorf("alert holds contact details: %s", as[0].Message)
	}

	// NOT-8: what was queued for him is skipped, not sent.
	rec := &recorder{}
	f.deliverAt(t, rec, now)
	for _, m := range rec.msgs {
		if strings.Contains(m.To.Address, "elder.able") {
			t.Errorf("sent to the deactivated man: %s", m.Subject)
		}
	}
	if f.statuses(t)[notice.KindAssigned][outbox.Skipped] != 1 {
		t.Errorf("assigned notice not skipped: %v", f.statuses(t))
	}

	if _, err := f.deactivate(t, "Elder Able", now); !errors.Is(err, flow.ErrAlreadyInactive) {
		t.Errorf("again: err = %v", err)
	}
}

// OFF-3, CRC-7: after the deadline his positions aren't offered; the
// administrator and the service's lead are told, and the message says he
// was deactivated.
func TestDeactivateAfterDeadline(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	if err := dayof.SetForService(ctx, f.d, f.services[0].ID, f.officerID(t, "Elder Archer")); err != nil {
		t.Fatal(err)
	}
	dz, err := f.deactivate(t, "Elder Able", deadline.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(dz.Released) != 2 || dz.Released[0].How != flow.HowLate {
		t.Errorf("Released = %+v", dz.Released)
	}
	if _, ok, _ := offer.OpenFor(ctx, f.d, f.at(t, 0, "L1").ID); ok {
		t.Error("offered after the deadline")
	}
	to := map[string]int{}
	for _, it := range f.items(t, notice.KindLate) {
		to[it.To.String()]++
		var p notice.Payload
		json.Unmarshal(it.Payload, &p)
		if !p.Deactivated {
			t.Errorf("late notice not marked deactivated: %s", it.Payload)
		}
	}
	avery, _ := staff.ByName(ctx, f.d, "Admin Avery")
	archer := person.OfficerRef(f.officerID(t, "Elder Archer")).String()
	if to[person.StaffRef(avery.ID).String()] != 2 || to[archer] != 1 || len(to) != 2 {
		t.Errorf("late notices to %v; want the admin twice and service 1's lead once", to)
	}
}

// OFF-3: in a lineup not yet published the position just opens; it is
// offered when the lineup publishes (CRC-10).
func TestDeactivateDraft(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	dz, err := f.deactivate(t, "Elder Able", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dz.Released) != 2 || dz.Released[0].How != flow.HowOpen {
		t.Errorf("Released = %+v", dz.Released)
	}
	a := f.at(t, 0, "L1")
	if _, ok, _ := offer.OpenFor(ctx, f.d, a.ID); a.State != lineup.Open || ok {
		t.Errorf("L1 is %s, offered %v", a.State, ok)
	}
}

// OFF-3: services already started keep him; later ones don't.
func TestDeactivateLeavesPastServices(t *testing.T) {
	f := newFx(t)
	f.publishAll(t)
	between := time.Date(2027, 1, 3, 10, 0, 0, 0, lineup.Zone) // service 1 at 9:30 has started
	dz, err := f.deactivate(t, "Elder Able", between)
	if err != nil {
		t.Fatal(err)
	}
	if len(dz.Released) != 1 || dz.Released[0].Service.ServiceNo != 2 {
		t.Errorf("Released = %+v", dz.Released)
	}
	if a := f.at(t, 0, "L1"); a.State != lineup.Assigned || a.OfficerID != f.officerID(t, "Elder Able") {
		t.Errorf("service 1 L1 changed: %+v", a)
	}
}

// OFF-3, STB-2, DAY-1: he leaves standby lists and stops leading the
// services he was chosen for. The preview changes nothing; reactivating
// restores nothing.
func TestDeactivateStandbyAndLead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	norris := f.officerID(t, "Deacon Norris") // Team B: not serving in January
	for _, s := range f.services {
		if err := f.inTx(t, func(tx *sql.Tx) error { return standby.Join(ctx, tx, s.ID, norris, now) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := dayof.SetForService(ctx, f.d, f.services[1].ID, norris); err != nil {
		t.Fatal(err)
	}
	withdraw, err := token.NewForService(ctx, f.d, f.services[0].ID, norris, token.StandbyWithdraw, now.Add(240*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	pv, err := flow.PreviewDeactivation(ctx, f.d, norris, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Standby) != 2 || len(pv.LeadOf) != 1 || pv.Default || len(pv.Released) != 0 || len(pv.Roster) == 0 {
		t.Errorf("preview = %+v", pv)
	}
	if on, _ := standby.On(ctx, f.d, f.services[0].ID, norris); !on {
		t.Fatal("the preview changed standby")
	}

	if _, err := f.deactivate(t, "Deacon Norris", now); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.services {
		if on, _ := standby.On(ctx, f.d, s.ID, norris); on {
			t.Errorf("still on standby for service %d", s.ServiceNo)
		}
	}
	if id, _ := dayof.Own(ctx, f.d, f.services[1].ID); id != 0 {
		t.Error("still service 2's lead")
	}
	if lead, err := dayof.Lead(ctx, f.d, f.services[1].ID); err != nil || lead.Name != "Elder Able" {
		t.Errorf("service 2 lead = %v, %v; want the default", lead.Name, err)
	}
	if _, err := flow.Apply(ctx, f.d, withdraw, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("withdraw link: err = %v", err)
	}

	if err := f.inTx(t, func(tx *sql.Tx) error { return flow.ReactivateOfficer(ctx, tx, norris) }); err != nil {
		t.Fatal(err)
	}
	o, _ := officer.Get(ctx, f.d, norris)
	on, _ := standby.On(ctx, f.d, f.services[0].ID, norris)
	if !o.Active || on {
		t.Errorf("after reactivating: active %v, on standby %v", o.Active, on)
	}
}

// ACC-3: the last active administrator can't be deactivated, and then
// nothing changes.
func TestDeactivateLastAdmin(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	able := f.officerID(t, "Elder Able")
	if err := access.Grant(ctx, f.d, person.OfficerRef(able), access.Admin, "cli"); err != nil {
		t.Fatal(err)
	}
	avery, _ := staff.ByName(ctx, f.d, "Admin Avery")
	if err := access.SetActive(ctx, f.d, person.StaffRef(avery.ID), false); err != nil {
		t.Fatal(err)
	}
	_, err := f.deactivate(t, "Elder Able", now)
	if !errors.Is(err, access.ErrLastAdmin) {
		t.Fatalf("err = %v, want the last-administrator refusal", err)
	}
	if a := f.at(t, 0, "L1"); a.State != lineup.Assigned || a.OfficerID != able {
		t.Errorf("L1 changed: %+v", a)
	}
	if o, _ := officer.Get(ctx, f.d, able); !o.Active {
		t.Error("deactivated anyway")
	}
}
