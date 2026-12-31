package scheduler_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
)

var quiet = slog.New(slog.DiscardHandler)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// call is one run of a stub job.
type call struct {
	key string
	at  time.Time
}

// stubs records each run and queues one outbox item inside the job's
// transaction, so a run that is rolled back leaves no item behind.
type stubs struct {
	mu    sync.Mutex
	calls []call
	fail  func(j scheduler.Job, attempt int) error // nil: never fail
	tries map[string]int
}

func (s *stubs) runs() map[string]scheduler.Run {
	run := func(ctx context.Context, tx *sql.Tx, j scheduler.Job, now time.Time) (string, error) {
		if _, err := outbox.Enqueue(ctx, tx, outbox.Item{
			SendKey: "stub:" + j.Key, Kind: "stub", To: person.OfficerRef(5),
		}, now); err != nil {
			return "", err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.tries == nil {
			s.tries = map[string]int{}
		}
		s.tries[j.Key]++
		if s.fail != nil {
			if err := s.fail(j, s.tries[j.Key]); err != nil {
				return "", err // the item above is rolled back
			}
		}
		s.calls = append(s.calls, call{j.Key, now})
		return "stub ran", nil
	}
	return map[string]scheduler.Run{scheduler.Publish: run, scheduler.Reminder: run, scheduler.Deadline: run}
}

func (s *stubs) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.key == key {
			n++
		}
	}
	return n
}

type fx struct {
	d        *sql.DB
	services []lineup.Service
	clk      *clock
	stubs    *stubs
	s        *scheduler.Scheduler
}

func newFx(t *testing.T, date string) *fx {
	t.Helper()
	d := dbtest.Seeded(t)
	day, _ := lineup.ParseDate(date)
	ss, err := lineup.GenerateMorning(context.Background(), d, day, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	// Made well before any job is due, whatever today's date: a service
	// added after its jobs were due is never late.
	if _, err := d.Exec(`UPDATE services SET created_at = '2026-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	f := &fx{d: d, services: ss, clk: &clock{}, stubs: &stubs{}}
	f.s = &scheduler.Scheduler{DB: d, Runs: f.stubs.runs(), Now: f.clk.Now, Log: quiet}
	return f
}

func (f *fx) tick(t *testing.T) scheduler.Stats {
	t.Helper()
	st, err := f.s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// walk ticks every step from one time to another.
func (f *fx) walk(t *testing.T, from, to time.Time, step time.Duration) {
	t.Helper()
	for f.clk.Set(from); !f.clk.Now().After(to); f.clk.Add(step) {
		f.tick(t)
	}
}

func key(kind string, s lineup.Service) string { return scheduler.Key(kind, s.ID) }

func (f *fx) job(t *testing.T, kind string, s lineup.Service) scheduler.Job {
	t.Helper()
	js, err := scheduler.List(context.Background(), f.d, "2000-01-01")
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range js {
		if j.Key == key(kind, s) {
			return j
		}
	}
	t.Fatalf("no job %s", key(kind, s))
	return scheduler.Job{}
}

func openAlerts(t *testing.T, d *sql.DB) []alert.Alert {
	t.Helper()
	as, err := alert.Open(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

func outboxCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	its, err := outbox.List(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return len(its)
}

// NFR-7, CAL-7: stepping the clock through a service's two weeks, each
// job runs exactly once, in order, at its Eastern time,
// including across both daylight saving changes.
func TestEachJobRunsOnceOnTime(t *testing.T) {
	cases := []struct {
		date                        string
		publish, reminder, deadline string
	}{
		{"2027-01-03", "2026-12-24T14:00:00Z", "2026-12-30T14:00:00Z", "2027-01-01T22:00:00Z"},
		{"2027-03-21", "2027-03-11T14:00:00Z", "2027-03-17T13:00:00Z", "2027-03-19T21:00:00Z"},
		{"2027-11-07", "2027-10-28T13:00:00Z", "2027-11-03T13:00:00Z", "2027-11-05T21:00:00Z"},
	}
	for _, c := range cases {
		t.Run(c.date, func(t *testing.T) {
			t.Parallel()
			f := newFx(t, c.date)
			day, _ := lineup.ParseDate(c.date) // midnight UTC: hourly ticks land on each due time
			f.walk(t, day.AddDate(0, 0, -12), day.AddDate(0, 0, 1), time.Hour)

			want := map[string]time.Time{
				scheduler.Publish: utc(c.publish), scheduler.Reminder: utc(c.reminder), scheduler.Deadline: utc(c.deadline),
			}
			if len(f.stubs.calls) != 6 {
				t.Fatalf("%d runs, want 6 (3 jobs × 2 services): %+v", len(f.stubs.calls), f.stubs.calls)
			}
			for _, s := range f.services {
				var last time.Time
				for _, k := range []string{scheduler.Publish, scheduler.Reminder, scheduler.Deadline} {
					if n := f.stubs.count(key(k, s)); n != 1 {
						t.Errorf("%s ran %d times", key(k, s), n)
					}
					j := f.job(t, k, s)
					if j.Status != scheduler.Done || !j.DueAt.Equal(want[k]) {
						t.Errorf("%s: status %s, due %v; want done, %v", j.Key, j.Status, j.DueAt, want[k])
					}
					if !j.RanAt.Equal(want[k]) {
						t.Errorf("%s ran at %v, due %v", j.Key, j.RanAt, want[k])
					}
					if !j.RanAt.After(last) {
						t.Errorf("%s ran out of order", j.Key)
					}
					last = j.RanAt
				}
			}
			if as := openAlerts(t, f.d); len(as) != 0 {
				t.Errorf("alerts on an on-time run: %+v", as)
			}
			if n := outboxCount(t, f.d); n != 6 {
				t.Errorf("outbox has %d items, want 6", n)
			}
		})
	}
}

// NFR-7: nothing runs or is sent for a cancelled service.
func TestCancelledServiceRunsNothing(t *testing.T) {
	f := newFx(t, "2027-01-03")
	ctx := context.Background()
	f.clk.Set(utc("2026-12-20T12:00:00Z"))
	f.tick(t) // plan
	if _, err := f.d.ExecContext(ctx, `UPDATE services SET status = 'cancelled' WHERE id = ?`, f.services[0].ID); err != nil {
		t.Fatal(err)
	}
	f.walk(t, utc("2026-12-20T12:00:00Z"), utc("2027-01-04T00:00:00Z"), time.Hour)
	for _, k := range []string{scheduler.Publish, scheduler.Reminder, scheduler.Deadline} {
		if n := f.stubs.count(key(k, f.services[0])); n != 0 {
			t.Errorf("%s ran for a cancelled service", k)
		}
		if j := f.job(t, k, f.services[0]); j.Status != scheduler.Skipped || j.Note != "service cancelled" {
			t.Errorf("%s: %s %q", j.Key, j.Status, j.Note)
		}
		if n := f.stubs.count(key(k, f.services[1])); n != 1 {
			t.Errorf("%s for the other service ran %d times", k, n)
		}
	}
	if n := outboxCount(t, f.d); n != 3 {
		t.Errorf("outbox has %d items, want 3 (other service only)", n)
	}
	if as := openAlerts(t, f.d); len(as) != 0 {
		t.Errorf("a cancellation raised alerts: %+v", as)
	}
}

// CAL-8: changing a setting moves pending jobs, not ones already done.
func TestSettingsMovePendingJobs(t *testing.T) {
	ctx := context.Background()
	f := newFx(t, "2027-01-03")
	f.walk(t, utc("2026-12-24T13:00:00Z"), utc("2026-12-24T14:00:00Z"), time.Hour) // publish runs
	if err := settings.Set(ctx, f.d, settings.PublishDays, "12", "cli"); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, f.d, settings.ReminderAt, "07:30", "cli"); err != nil {
		t.Fatal(err)
	}
	f.tick(t)
	s := f.services[0]
	if j := f.job(t, scheduler.Publish, s); !j.DueAt.Equal(utc("2026-12-24T14:00:00Z")) {
		t.Errorf("a done publish moved to %v", j.DueAt)
	}
	if j := f.job(t, scheduler.Reminder, s); !j.DueAt.Equal(utc("2026-12-30T12:30:00Z")) {
		t.Errorf("reminder due %v, want 07:30 EST", j.DueAt)
	}

	// Moving the service moves its pending jobs too.
	if _, err := f.d.ExecContext(ctx, `UPDATE services SET date = '2027-01-10' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	f.tick(t)
	if j := f.job(t, scheduler.Deadline, s); !j.DueAt.Equal(utc("2027-01-08T22:00:00Z")) {
		t.Errorf("deadline due %v after the move", j.DueAt)
	}
}

// NFR-7: a run interrupted part way (here, failing after writing) leaves
// none of its work behind; after a restart, it runs again exactly once.
func TestRestartMidRun(t *testing.T) {
	f := newFx(t, "2027-01-03")
	f.stubs.fail = func(j scheduler.Job, attempt int) error {
		if j.Kind == scheduler.Publish && attempt == 1 {
			return errors.New("power cut")
		}
		return nil
	}
	f.clk.Set(utc("2026-12-24T14:00:00Z"))
	st := f.tick(t)
	if st.Retried != 2 || st.Ran != 0 {
		t.Errorf("first tick: %+v", st)
	}
	if n := outboxCount(t, f.d); n != 0 {
		t.Fatalf("an interrupted run left %d outbox items", n)
	}

	// A new scheduler, as after a restart, on the same database.
	f.s = &scheduler.Scheduler{DB: f.d, Runs: f.stubs.runs(), Now: f.clk.Now, Log: quiet}
	f.clk.Add(time.Minute)
	f.tick(t)
	f.clk.Add(time.Minute)
	f.tick(t)
	for _, s := range f.services {
		j := f.job(t, scheduler.Publish, s)
		if j.Status != scheduler.Done || j.Attempts != 2 || j.LastError != "power cut" {
			t.Errorf("%s: %+v", j.Key, j)
		}
		if n := f.stubs.count(j.Key); n != 1 {
			t.Errorf("%s completed %d times", j.Key, n)
		}
	}
	if n := outboxCount(t, f.d); n != 2 {
		t.Errorf("outbox has %d items, want 2", n)
	}
}

// NFR-10: a job that keeps failing is marked failed and the
// administrator is alerted; while it is retrying, later jobs for the
// same service wait.
func TestFailingJobAlerts(t *testing.T) {
	f := newFx(t, "2027-01-03")
	s := f.services[0]
	f.stubs.fail = func(j scheduler.Job, _ int) error {
		if j.Key == key(scheduler.Reminder, s) {
			return errors.New("template broken")
		}
		return nil
	}
	// Publish runs (late); the reminder fails on each tick.
	f.clk.Set(utc("2026-12-30T14:00:00Z"))
	f.tick(t)
	f.clk.Add(time.Minute)
	f.tick(t)
	if j := f.job(t, scheduler.Reminder, s); j.Status != scheduler.Pending || j.Attempts != 2 {
		t.Errorf("after 2 tries: %+v", j)
	}
	f.clk.Add(time.Minute)
	st := f.tick(t)
	if st.Failed != 1 {
		t.Errorf("third tick: %+v", st)
	}
	if j := f.job(t, scheduler.Reminder, s); j.Status != scheduler.Failed || j.LastError != "template broken" {
		t.Errorf("after 3 tries: %+v", j)
	}
	var as []alert.Alert // publish also ran late here; look at failures only
	for _, a := range openAlerts(t, f.d) {
		if a.Kind == alert.JobFailed {
			as = append(as, a)
		}
	}
	if len(as) != 1 || as[0].Kind != alert.JobFailed || !strings.Contains(as[0].Message, "template broken") ||
		!strings.Contains(as[0].Message, "Sun Jan 3, 2027") {
		t.Errorf("alerts: %+v", as)
	}
	// The deadline still runs: a failed job doesn't block the rest.
	f.walk(t, utc("2027-01-01T22:00:00Z"), utc("2027-01-01T22:00:00Z"), time.Minute)
	if f.job(t, scheduler.Deadline, s).Status != scheduler.Done {
		t.Error("deadline didn't run after a failed reminder")
	}
}

// A retrying job holds back the next one for its service.
func TestRetryHoldsBackLaterJobs(t *testing.T) {
	f := newFx(t, "2027-01-03")
	s := f.services[0]
	f.stubs.fail = func(j scheduler.Job, attempt int) error {
		if j.Key == key(scheduler.Publish, s) && attempt < 3 {
			return errors.New("busy")
		}
		return nil
	}
	// Down until after the reminder: publish and reminder are both due.
	f.clk.Set(utc("2026-12-30T15:00:00Z"))
	f.tick(t)
	if f.stubs.count(key(scheduler.Reminder, s)) != 0 {
		t.Fatal("reminder ran before publish")
	}
	f.clk.Add(time.Minute)
	f.tick(t)
	f.clk.Add(time.Minute)
	f.tick(t)
	pub, rem := f.job(t, scheduler.Publish, s), f.job(t, scheduler.Reminder, s)
	if pub.Status != scheduler.Done || rem.Status != scheduler.Done || !rem.RanAt.After(pub.RanAt.Add(-time.Second)) {
		t.Errorf("publish %+v, reminder %+v", pub, rem)
	}
}

// NFR-7: after downtime across send times, jobs catch up while useful,
// and each late or missed run alerts the administrator.
func TestCatchUpAfterDowntime(t *testing.T) {
	t.Run("down until day −3", func(t *testing.T) {
		f := newFx(t, "2027-01-03")
		f.clk.Set(utc("2026-12-22T12:00:00Z")) // day −12, before anything
		f.tick(t)
		f.clk.Set(utc("2026-12-31T15:00:00Z")) // back on day −3
		f.tick(t)
		for _, s := range f.services {
			for _, k := range []string{scheduler.Publish, scheduler.Reminder} {
				if j := f.job(t, k, s); j.Status != scheduler.Done {
					t.Errorf("%s: %s", j.Key, j.Status)
				}
			}
			if j := f.job(t, scheduler.Deadline, s); j.Status != scheduler.Pending {
				t.Errorf("deadline ran early: %s", j.Status)
			}
		}
		as := openAlerts(t, f.d)
		if len(as) != 4 {
			t.Fatalf("alerts: %+v", as)
		}
		for _, a := range as {
			if a.Kind != alert.JobLate || !strings.Contains(a.Message, "late") {
				t.Errorf("alert %+v", a)
			}
		}
		if !strings.Contains(as[0].Message, "publish ran 7 days late") || !strings.Contains(as[0].Message, "Thu Dec 24 9:00 am EST") {
			t.Errorf("message: %s", as[0].Message)
		}
	})

	t.Run("down until after the deadline", func(t *testing.T) {
		f := newFx(t, "2027-01-03")
		f.clk.Set(utc("2026-12-22T12:00:00Z"))
		f.tick(t)
		f.clk.Set(utc("2027-01-02T13:00:00Z")) // day −1, 8 am
		f.tick(t)
		for _, s := range f.services {
			if j := f.job(t, scheduler.Publish, s); j.Status != scheduler.Done {
				t.Errorf("publish: %s", j.Status)
			}
			if j := f.job(t, scheduler.Reminder, s); j.Status != scheduler.Skipped || !strings.Contains(j.Note, "deadline had already passed") {
				t.Errorf("reminder: %s %q", j.Status, j.Note)
			}
			if j := f.job(t, scheduler.Deadline, s); j.Status != scheduler.Done {
				t.Errorf("deadline: %s", j.Status)
			}
			if f.stubs.count(key(scheduler.Reminder, s)) != 0 {
				t.Error("a reminder ran after the deadline")
			}
		}
		kinds := map[string]int{}
		for _, a := range openAlerts(t, f.d) {
			kinds[a.Kind]++
		}
		if kinds[alert.JobLate] != 4 || kinds[alert.JobMissed] != 2 {
			t.Errorf("alerts by kind: %v", kinds)
		}
	})

	t.Run("down until the 1st service started", func(t *testing.T) {
		f := newFx(t, "2027-01-03")
		f.clk.Set(utc("2026-12-22T12:00:00Z"))
		f.tick(t)
		f.clk.Set(utc("2027-01-03T15:00:00Z")) // 10 am: 1st service under way, 2nd at 11
		f.tick(t)
		first, second := f.services[0], f.services[1]
		for _, k := range []string{scheduler.Publish, scheduler.Reminder, scheduler.Deadline} {
			if j := f.job(t, k, first); j.Status != scheduler.Skipped || !strings.Contains(j.Note, "already started") {
				t.Errorf("1st service %s: %s %q", k, j.Status, j.Note)
			}
		}
		if f.job(t, scheduler.Publish, second).Status != scheduler.Done ||
			f.job(t, scheduler.Reminder, second).Status != scheduler.Skipped ||
			f.job(t, scheduler.Deadline, second).Status != scheduler.Done {
			t.Error("2nd service didn't catch up")
		}
		if n := outboxCount(t, f.d); n != 2 {
			t.Errorf("outbox has %d items, want 2 (2nd service publish and deadline)", n)
		}
	})
}

// Ticking repeatedly at the same moment changes nothing more (NFR-7).
func TestTickIsIdempotent(t *testing.T) {
	f := newFx(t, "2027-01-03")
	f.clk.Set(utc("2027-01-02T00:00:00Z"))
	f.tick(t)
	n := len(f.stubs.calls)
	for range 3 {
		if st := f.tick(t); st != (scheduler.Stats{}) {
			t.Errorf("repeat tick did %+v", st)
		}
	}
	if len(f.stubs.calls) != n {
		t.Error("repeat ticks ran jobs")
	}
}

// Loop calls OK after each tick that succeeds and never after one that
// fails, so the outside heartbeat stops when the scheduler is stuck
// (NFR-10).
func TestLoopCallsOKOnlyAfterGoodTicks(t *testing.T) {
	d := dbtest.Seeded(t)
	var mu sync.Mutex
	var oks int
	var failing = true
	ticks := make(chan struct{}, 100)
	s := &scheduler.Scheduler{DB: d, Log: quiet,
		Prepare: func(ctx context.Context, now time.Time) error {
			mu.Lock()
			defer mu.Unlock()
			defer func() { ticks <- struct{}{} }()
			if failing {
				return errors.New("stuck")
			}
			return nil
		},
		OK: func(ctx context.Context, now time.Time) {
			mu.Lock()
			oks++
			mu.Unlock()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Loop(ctx, 10*time.Millisecond) }()
	for range 3 {
		<-ticks
	}
	mu.Lock()
	if oks != 0 {
		t.Errorf("OK called %d times after failed ticks", oks)
	}
	failing = false
	mu.Unlock()
	for range 3 {
		<-ticks
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if oks < 2 {
		t.Errorf("OK called %d times after good ticks, want at least 2", oks)
	}
}
