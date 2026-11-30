package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// CAL-5, ACC-5, NOT-6, NOT-8: cancelling a published service tells each
// man serving or standing by, once, and nobody else; switches off its
// links; stops offering its open positions; and skips its jobs. Messages
// already waiting for it are no longer sent.
func TestCancelService(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	if err := scheduler.Plan(ctx, f.d, now); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Publish(ctx, f.d, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	second := f.services[1] // its W10 is vacant, so it is being offered
	norris := f.officerID(t, "Deacon Norris")
	if err := f.inTx(t, func(tx *sql.Tx) error { return standby.Join(ctx, tx, second.ID, norris, now) }); err != nil {
		t.Fatal(err)
	}
	link := f.link(t, f.at(t, 1, "L1"), token.Confirm)
	f.deliverAt(t, &recorder{}, now) // the men are told of their positions
	// Elder Bishop (L2) has been deactivated by hand: nothing goes to him.
	if _, err := f.d.Exec(`UPDATE officers SET active = 0 WHERE name = 'Elder Bishop'`); err != nil {
		t.Fatal(err)
	}

	var told int
	err := f.inTx(t, func(tx *sql.Tx) (err error) {
		told, err = flow.CancelService(ctx, tx, second.ID, "", "admin-ui", now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if told != 20 { // 19 serving plus Deacon Norris on standby
		t.Errorf("told %d men, want 20", told)
	}
	if s := f.service(t, 1); s.Status != lineup.Cancelled {
		t.Errorf("service status %s", s.Status)
	}
	as, _ := lineup.Assignments(ctx, f.d, second.ID)
	for _, a := range as {
		if a.State != lineup.Cancelled {
			t.Errorf("%s still %s", a.Position.Code, a.State)
		}
	}
	if _, err := token.Lookup(ctx, f.d, link, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("old confirm link: %v, want revoked", err)
	}
	os, _ := offer.ForService(ctx, f.d, second.ID)
	for _, o := range os {
		if o.Status != "closed" {
			t.Errorf("opening %d still %s", o.ID, o.Status)
		}
	}
	var pending int
	f.d.QueryRow(`SELECT count(*) FROM jobs WHERE service_id = ? AND status = 'pending'`, second.ID).Scan(&pending)
	if pending != 0 {
		t.Errorf("%d jobs still pending", pending)
	}
	if s := f.service(t, 0); s.Status != lineup.Published {
		t.Errorf("the 1st service changed: %s", s.Status)
	}

	// A reminder queued before the cancellation isn't sent after it.
	if _, err := notice.EnqueueReminder(ctx, f.d, f.at(t, 1, "L3"), now); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	f.deliverAt(t, rec, now.Add(time.Minute))
	cancelled := 0
	for _, m := range rec.msgs {
		if strings.HasPrefix(m.Subject, "Cancelled:") {
			cancelled++
			if !strings.Contains(m.Text, "11:00 am (2nd service)") {
				t.Errorf("cancellation to %s names the wrong service:\n%s", m.To.Address, m.Text)
			}
			if m.To.Name == "Elder Bishop" {
				t.Error("a deactivated man was told (NOT-8)")
			}
		}
		if strings.Contains(m.Text, "11:00 am") && !strings.HasPrefix(m.Subject, "Cancelled:") {
			t.Errorf("a message for the cancelled service was still sent: %q to %s", m.Subject, m.To.Address)
		}
	}
	if cancelled != 19 { // Elder Bishop skipped
		t.Errorf("%d cancellations sent, want 19", cancelled)
	}
	for _, it := range f.items(t, notice.KindCancelled) {
		if it.Status != outbox.Sent && it.Status != outbox.Skipped {
			t.Errorf("cancellation %s is %s", it.SendKey, it.Status)
		}
	}

	if err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.CancelService(ctx, tx, second.ID, "", "admin-ui", now)
		return err
	}); !errors.Is(err, flow.ErrNotPublished) {
		t.Errorf("cancelling twice: %v", err)
	}
	if err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.CancelService(ctx, tx, f.services[0].ID, "", "admin-ui", eastern("2027-01-03 09:30"))
		return err
	}); !errors.Is(err, flow.ErrStarted) {
		t.Errorf("cancelling a started service: %v", err)
	}
}

func change(t *testing.T, tx *sql.Tx, c calendar.Change) {
	t.Helper()
	if _, err := calendar.Save(context.Background(), tx, c, "test", now); err != nil {
		t.Fatal(err)
	}
}

func reconcile(t *testing.T, d *sql.DB, key string, at time.Time, c *calendar.Change) flow.Impact {
	t.Helper()
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if c != nil {
		change(t, tx, *c)
	}
	im, err := flow.Reconcile(ctx, tx, key, "admin-ui", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return im
}

// CAL-3: a draft moved within the window is deleted and generated
// again on its new date at once; nobody is told.
func TestReconcileDraft(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	at := eastern("2026-12-21 09:00")
	if ss := generateAt(t, d, at); len(ss) != 2 {
		t.Fatalf("generated %d", len(ss))
	}
	im := reconcile(t, d, "2027-01-morning", at, &calendar.Change{Occurrence: "2027-01-morning",
		Date: "2027-01-03", Format: "morning", Times: []string{"10:00"}})
	if len(im.Drafts) != 2 || len(im.Published) != 0 || im.Men != 0 {
		t.Errorf("impact = %+v", im)
	}
	ss, _ := lineup.ForOccasion(ctx, d, "2027-01-morning")
	if len(ss) != 1 || ss[0].StartTime != "10:00" || ss[0].Status != lineup.Draft {
		t.Errorf("after the change: %+v", ss)
	}
	if its, _ := outbox.List(ctx, d); len(its) != 0 {
		t.Errorf("%d messages queued for a draft change", len(its))
	}
	// Nothing to do the second time.
	if im := reconcile(t, d, "2027-01-morning", at, nil); !im.None() {
		t.Errorf("second reconcile: %+v", im)
	}
	// Cancelled: the draft goes, and none is generated.
	reconcile(t, d, "2027-01-morning", at, &calendar.Change{Occurrence: "2027-01-morning", Cancelled: true})
	if ss, _ := lineup.Services(ctx, d, "2027-01-03"); len(ss) != 0 {
		t.Errorf("services after cancelling a draft: %+v", ss)
	}
}

// CAL-5, CAL-6: a published service moved into another month is
// cancelled, its men told it moved, and the new date generated afresh
// from that month's roster. Moving it back works too.
func TestReconcilePublishedMove(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	at := eastern("2026-12-21 09:00")
	generateAt(t, d, at)
	if _, err := flow.Publish(ctx, d, "2027-01-03", at); err != nil {
		t.Fatal(err)
	}
	move := calendar.Change{Occurrence: "2027-01-morning", Date: "2026-12-27", Format: "morning",
		Times: []string{"09:30", "11:00"}}
	// The impact is worked out before anything changes.
	tx, _ := d.BeginTx(ctx, nil)
	change(t, tx, move)
	im, err := flow.ImpactOf(ctx, tx, "2027-01-morning", at)
	tx.Rollback()
	if err != nil || len(im.Published) != 2 || im.Men != 26 || im.MovedTo != "2026-12-27" {
		t.Fatalf("impact = %+v %v", im, err) // 13 REs in both, plus 7 and 6 deacons: 26 different men
	}

	reconcile(t, d, "2027-01-morning", at, &move)
	ss, _ := lineup.ForOccasion(ctx, d, "2027-01-morning")
	if len(ss) != 2 || ss[0].Date != "2026-12-27" || ss[0].DeaconTeam != "B" || ss[0].Status != lineup.Draft {
		t.Fatalf("moved services: %+v", ss)
	}
	var moved int
	for _, it := range func() []outbox.Item { its, _ := outbox.List(ctx, d); return its }() {
		if it.Kind == notice.KindCancelled && strings.Contains(string(it.Payload), `"moved_to":"2026-12-27"`) {
			moved++
		}
	}
	if moved != 39 {
		t.Errorf("%d moved notices, want 39: one per man per service, and the REs serve in both", moved)
	}
	old, _ := lineup.Services(ctx, d, "2027-01-03")
	for _, s := range old {
		if s.Status != lineup.Cancelled {
			t.Errorf("old service %d is %s", s.ServiceNo, s.Status)
		}
	}

	// Back to the rule: the draft on Dec 27 goes, Jan 3 is generated again.
	tx, _ = d.BeginTx(ctx, nil)
	if err := calendar.Reset(ctx, tx, "2027-01-morning"); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Reconcile(ctx, tx, "2027-01-morning", "admin-ui", at); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	ss, _ = lineup.ForOccasion(ctx, d, "2027-01-morning")
	if len(ss) != 2 || ss[0].Date != "2027-01-03" || ss[0].Status != lineup.Draft || ss[0].DeaconTeam != "A" {
		t.Errorf("back on the rule: %+v", ss)
	}
}

// A change to a service that has started is refused; a frozen one can
// still be cancelled.
func TestReconcileStartedAndFrozen(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	at := eastern("2026-12-21 09:00")
	generateAt(t, d, at)
	if _, err := flow.Publish(ctx, d, "2027-01-03", at); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE services SET frozen_at = '2027-01-01T22:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	cancel := calendar.Change{Occurrence: "2027-01-morning", Cancelled: true}

	tx, _ := d.BeginTx(ctx, nil)
	change(t, tx, cancel)
	_, err := flow.Reconcile(ctx, tx, "2027-01-morning", "admin-ui", eastern("2027-01-03 10:00"))
	tx.Rollback()
	if !errors.Is(err, flow.ErrStarted) {
		t.Errorf("changing a started service: %v", err)
	}

	im := reconcile(t, d, "2027-01-morning", eastern("2027-01-02 12:00"), &cancel)
	if len(im.Published) != 2 {
		t.Errorf("frozen cancel impact = %+v", im)
	}
	for _, s := range func() []lineup.Service { ss, _ := lineup.Services(ctx, d, "2027-01-03"); return ss }() {
		if s.Status != lineup.Cancelled {
			t.Errorf("frozen service %d is %s", s.ServiceNo, s.Status)
		}
	}
}

// CAL-5: a man whose position email was still waiting (paused, or not
// yet sent) when the service was cancelled is told nothing; a man on
// standby, who signed up himself, is told.
func TestCancelBeforeTold(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	if _, err := flow.Publish(ctx, f.d, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	norris := f.officerID(t, "Deacon Norris")
	if err := f.inTx(t, func(tx *sql.Tx) error { return standby.Join(ctx, tx, f.services[0].ID, norris, now) }); err != nil {
		t.Fatal(err)
	}
	if err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.CancelService(ctx, tx, f.services[0].ID, "", "admin-ui", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	f.deliverAt(t, rec, now.Add(time.Minute))
	for _, m := range rec.msgs {
		if strings.Contains(m.Text, "9:30 am (1st service)") && m.To.Name != "Deacon Norris" {
			t.Errorf("%q sent to %s, who was never told of the service", m.Subject, m.To.Name)
		}
	}
	var told bool
	for _, m := range rec.msgs {
		told = told || (m.To.Name == "Deacon Norris" && strings.HasPrefix(m.Subject, "Cancelled:"))
	}
	if !told {
		t.Error("the standby man wasn't told")
	}
}
