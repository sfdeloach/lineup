package flow_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
)

// tickAt runs the real jobs once, as of t.
func (f fx) tickAt(tb testing.TB, t time.Time) scheduler.Stats {
	tb.Helper()
	s := &scheduler.Scheduler{DB: f.d, Runs: flow.Jobs(), Now: func() time.Time { return t },
		Log: slog.New(slog.DiscardHandler)}
	st, err := s.Tick(context.Background())
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// kinds counts queued outbox items by kind.
func (f fx) kinds(t *testing.T) map[string]int {
	t.Helper()
	its, err := outbox.List(context.Background(), f.d)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for _, it := range its {
		m[it.Kind]++
	}
	return m
}

func (f fx) service(t *testing.T, i int) lineup.Service {
	t.Helper()
	s, err := lineup.GetService(context.Background(), f.d, f.services[i].ID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// GEN-4: morning lineups publish automatically at 9:00 am Eastern ten
// days before, with no administrator action, and queue NOT-1 notices.
func TestScheduledPublish(t *testing.T) {
	f := newFx(t)
	f.tickAt(t, utc("2026-12-24T13:59:00Z")) // 8:59 am EST
	if s := f.service(t, 0); s.Status != lineup.Draft {
		t.Fatalf("published early: %s", s.Status)
	}
	if st := f.tickAt(t, utc("2026-12-24T14:00:00Z")); st.Ran != 2 {
		t.Errorf("stats %+v, want 2 publishes", st)
	}
	for i := range f.services {
		if s := f.service(t, i); s.Status != lineup.Published {
			t.Errorf("service %d: %s", i+1, s.Status)
		}
	}
	if k := f.kinds(t); k[notice.KindAssigned] != 39 {
		t.Errorf("queued %v, want 39 assigned", k)
	}
	f.tickAt(t, utc("2026-12-24T15:00:00Z"))
	if k := f.kinds(t); k[notice.KindAssigned] != 39 {
		t.Errorf("after another tick: %v", k)
	}
}

// A lineup published by hand first isn't published again.
func TestScheduledPublishAfterHandPublish(t *testing.T) {
	f := newFx(t)
	if _, err := flow.Publish(context.Background(), f.d, "2027-01-03", utc("2026-12-20T12:00:00Z")); err != nil {
		t.Fatal(err)
	}
	before := f.kinds(t)
	if st := f.tickAt(t, utc("2026-12-24T14:00:00Z")); st.Ran != 2 || st.Failed+st.Retried != 0 {
		t.Errorf("stats %+v", st)
	}
	js, _ := scheduler.List(context.Background(), f.d, "2027-01-03")
	if js[0].Kind != scheduler.Publish || js[0].Note != "already published" {
		t.Errorf("job %+v", js[0])
	}
	if after := f.kinds(t); after[notice.KindAssigned] != before[notice.KindAssigned] {
		t.Errorf("queued more: %v → %v", before, after)
	}
}

// confirm has the holder of a position confirm it.
func (f fx) confirm(t *testing.T, service int, code string) {
	t.Helper()
	ctx := context.Background()
	a := f.at(t, service, code)
	tx, _ := f.d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := lineup.Confirm(ctx, tx, a.ID, a.OfficerID, lineup.OfficerActor(a.OfficerID)); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
}

// NOT-2: 4 days before, only men who haven't confirmed are reminded.
func TestScheduledReminder(t *testing.T) {
	f := newFx(t)
	f.tickAt(t, utc("2026-12-24T14:00:00Z"))
	f.confirm(t, 0, "L1")
	f.confirm(t, 1, "W3")
	f.tickAt(t, utc("2026-12-30T13:59:00Z"))
	if k := f.kinds(t); k[notice.KindReminder] != 0 {
		t.Fatalf("reminded early: %v", k)
	}
	f.tickAt(t, utc("2026-12-30T14:00:00Z")) // 9:00 am EST, day −4
	if k := f.kinds(t); k[notice.KindReminder] != 37 {
		t.Errorf("queued %v, want 37 reminders (39 assigned, 2 confirmed)", k)
	}
	its, _ := outbox.List(context.Background(), f.d)
	confirmed := map[int64]bool{f.at(t, 0, "L1").ID: true, f.at(t, 1, "W3").ID: true}
	for _, it := range its {
		if it.Kind == notice.KindReminder {
			for id := range confirmed {
				if strings.Contains(it.SendKey, fmt.Sprintf("reminder:%d:", id)) {
					t.Errorf("reminder to a confirmed man: %s", it.SendKey)
				}
			}
		}
	}
}

// REC-1, NOT-3, NOT-11: at the deadline both services freeze; each
// administrator gets one summary for the day and each viewer one final
// lineup.
func TestScheduledDeadline(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	// A second administrator, an officer: roles are data (ACC-3).
	if err := access.Grant(ctx, f.d, person.OfficerRef(f.at(t, 0, "L1").OfficerID), access.Admin, "cli"); err != nil {
		t.Fatal(err)
	}
	f.tickAt(t, utc("2026-12-24T14:00:00Z"))
	f.tickAt(t, utc("2026-12-30T14:00:00Z"))
	f.tickAt(t, utc("2027-01-01T21:59:00Z"))
	if f.service(t, 0).Frozen() {
		t.Fatal("frozen early")
	}
	if st := f.tickAt(t, utc("2027-01-01T22:00:00Z")); st.Ran != 2 { // 5:00 pm EST, day −2
		t.Errorf("stats %+v", st)
	}
	for i := range f.services {
		if s := f.service(t, i); !s.Frozen() || s.FrozenAt != "2027-01-01T22:00:00Z" {
			t.Errorf("service %d frozen at %q", i+1, s.FrozenAt)
		}
	}
	k := f.kinds(t)
	if k[notice.KindSummary] != 2 || k[notice.KindFrozen] != 2 || k[notice.KindPublished] != 2 {
		t.Errorf("queued %v; want 2 summaries (2 admins), 2 final and 2 published lineups (2 viewers)", k)
	}
	js, _ := scheduler.List(ctx, f.d, "2027-01-03")
	for _, j := range js {
		if j.Status != scheduler.Done {
			t.Errorf("%s: %s", j.Key, j.Status)
		}
	}
	// The 2nd service's vacant W10 was being offered; freezing stops that (REC-1).
	if js[2].Note != "frozen; closed 0 open offers" || !strings.HasPrefix(js[5].Note, "frozen; closed 1 open offers") ||
		!strings.Contains(js[5].Note, "queued 2 deadline-summary") {
		t.Errorf("notes: %q / %q", js[2].Note, js[5].Note)
	}
}

// With the 2nd service cancelled, the 1st sends the day's notices alone.
func TestScheduledDeadlineWithCancelledService(t *testing.T) {
	f := newFx(t)
	f.tickAt(t, utc("2026-12-24T14:00:00Z"))
	if _, err := f.d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, f.services[1].ID); err != nil {
		t.Fatal(err)
	}
	f.tickAt(t, utc("2027-01-01T22:00:00Z"))
	if k := f.kinds(t); k[notice.KindSummary] != 1 || k[notice.KindFrozen] != 2 {
		t.Errorf("queued %v", k)
	}
	if f.service(t, 1).Frozen() {
		t.Error("a cancelled service froze")
	}
}

// ACC-8: each sweep deletes audit entries older than audit_months.
func TestSweepPrunesAudit(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Now() // settings.Set logs its change at the real time
	for _, at := range []time.Time{now.AddDate(0, -7, 0), now.AddDate(0, -5, 0)} {
		if err := audit.Record(ctx, d, audit.Entry{At: at, Actor: "cli", Kind: audit.Setting, Subject: "k", Action: "set"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := flow.Sweep(d, nil)(ctx, now); err != nil {
		t.Fatal(err)
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 2 {
		t.Fatalf("12 months: %d entries left, want 2", len(es))
	}
	if err := settings.Set(ctx, d, settings.AuditMonths, "6", "cli"); err != nil {
		t.Fatal(err)
	}
	if err := flow.Sweep(d, nil)(ctx, now); err != nil {
		t.Fatal(err)
	}
	es, _ := audit.List(ctx, d, 10)
	if len(es) != 2 || es[0].Subject != settings.AuditMonths { // the 5-month one and the change itself
		t.Errorf("6 months: entries %+v", es)
	}
}
