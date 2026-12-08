// Package scheduler runs Lineup's scheduled jobs in-process, over the
// jobs table (decision record 0001: no cron).
//
// Each service has three jobs, in order: publish (GEN-4), reminder
// (NOT-2) and deadline (freeze and summary, REC-1 and NOT-3). Their times
// come from the settings (CAL-8) and are worked out in Eastern time
// (CAL-7). Every tick plans jobs for new or changed services, then runs
// whatever is due.
//
// Nothing runs twice (NFR-7): a job's work and its "done" mark commit in
// one transaction, so a crash mid-run leaves the job pending with none
// of its work saved, and it runs again on the next tick. Its messages
// carry outbox send keys as a second guard.
//
// A run missed while the system was down catches up afterward, while it
// is still useful, and alerts the administrator (NFR-7, NFR-10):
//
//   - publish runs late any time before the service starts;
//   - the reminder runs only before the deadline;
//   - the deadline runs late any time before the service starts.
//
// A job too late to be useful is skipped with an alert. A job that runs
// more than Grace after its time also raises an alert. Nothing runs for
// a cancelled service.
package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/settings"
)

// Job kinds, in the order they run for a service.
const (
	Publish  = "publish"
	Reminder = "reminder"
	Deadline = "deadline"
)

var kinds = []string{Publish, Reminder, Deadline}

// Job statuses.
const (
	Pending = "pending"
	Done    = "done"
	Skipped = "skipped"
	Failed  = "failed"
)

// Grace is how late a job may run before the administrator is alerted.
const Grace = 10 * time.Minute

const stamp = "2006-01-02T15:04:05Z"

// Run is what a job does, inside the transaction that marks it done.
// It returns a short note on what it did, for the jobs list.
type Run func(ctx context.Context, tx *sql.Tx, j Job, now time.Time) (note string, err error)

// Job is one scheduled job.
type Job struct {
	ID        int64
	Key       string
	Kind      string
	Service   lineup.Service
	Due       settings.Due // all three times for the job's service
	DueAt     time.Time
	Status    string
	Attempts  int
	LastError string
	RanAt     time.Time
	Note      string
}

// Scheduler plans and runs jobs.
type Scheduler struct {
	DB          *sql.DB
	Runs        map[string]Run   // by kind
	Now         func() time.Time // defaults to time.Now
	MaxAttempts int              // defaults to 3
	Log         *slog.Logger     // defaults to slog.Default()

	// Prepare, if set, runs on every tick before jobs are planned: it
	// generates upcoming lineups from the calendar (CAL-1, GEN-1).
	Prepare func(ctx context.Context, now time.Time) error

	// Sweep, if set, runs on every tick after the jobs: it moves open
	// positions on to their next offer tier (CRC-3 to CRC-6).
	Sweep func(ctx context.Context, now time.Time) error

	// OK, if set, is called by Loop after each tick that succeeds, with
	// the tick's time: serve pings the outside heartbeat from it
	// (NFR-10). A failed tick doesn't call it, so the pings stop.
	OK func(ctx context.Context, now time.Time)
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Stats counts what one tick did.
type Stats struct {
	Ran, Skipped, Retried, Failed int
}

// Loop runs a tick every interval until ctx is done.
func (s *Scheduler) Loop(ctx context.Context, interval time.Duration) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		now := s.now()
		if _, err := s.Tick(ctx); err != nil {
			if ctx.Err() == nil {
				s.log().Error("scheduler tick failed", "err", err)
			}
		} else if s.OK != nil && ctx.Err() == nil {
			s.OK(ctx, now)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Tick plans jobs, then runs every job that is due.
func (s *Scheduler) Tick(ctx context.Context) (Stats, error) {
	if s.Prepare != nil {
		if err := s.Prepare(ctx, s.now()); err != nil {
			return Stats{}, fmt.Errorf("scheduler: prepare: %w", err)
		}
	}
	if err := Plan(ctx, s.DB, s.now()); err != nil {
		return Stats{}, err
	}
	var st Stats
	due, err := s.due(ctx)
	if err != nil {
		return st, err
	}
	for _, id := range due {
		if err := s.one(ctx, id, &st); err != nil {
			return st, err
		}
	}
	if s.Sweep != nil {
		if err := s.Sweep(ctx, s.now()); err != nil {
			return st, fmt.Errorf("scheduler: sweep: %w", err)
		}
	}
	return st, nil
}

// Plan makes sure every upcoming service has its three jobs, and moves
// pending jobs when the settings or the service date change. Pending
// jobs of a cancelled service are skipped (NFR-7). It is safe to call
// at any time; it changes only pending jobs.
func Plan(ctx context.Context, d *sql.DB, now time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	set, err := settings.Load(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE jobs SET status = 'skipped', note = 'service cancelled'
		WHERE status = 'pending'
		  AND service_id IN (SELECT id FROM services WHERE status = 'cancelled')`); err != nil {
		return err
	}

	// Services from yesterday on: anything older has started, and its
	// pending jobs are dealt with when they run.
	since := now.In(lineup.Zone).AddDate(0, 0, -1).Format(lineup.DateLayout)
	rows, err := tx.QueryContext(ctx, `
		SELECT id, date FROM services
		WHERE status <> 'cancelled' AND start_time IS NOT NULL AND date >= ?`, since)
	if err != nil {
		return err
	}
	type svc struct {
		id   int64
		date string
	}
	var ss []svc
	for rows.Next() {
		var v svc
		if err := rows.Scan(&v.id, &v.date); err != nil {
			rows.Close()
			return err
		}
		ss = append(ss, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, v := range ss {
		due, err := set.Due(v.date)
		if err != nil {
			return err
		}
		at := map[string]time.Time{Publish: due.Publish, Reminder: due.Reminder, Deadline: due.Deadline}
		for i, k := range kinds {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO jobs (key, kind, seq, service_id, due_at) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (key) DO UPDATE SET due_at = excluded.due_at WHERE status = 'pending'`,
				Key(k, v.id), k, i+1, v.id, at[k].UTC().Format(stamp)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// Key is the unique key of a service's job of one kind.
func Key(kind string, serviceID int64) string { return fmt.Sprintf("%s:svc:%d", kind, serviceID) }

// due lists pending jobs whose time has come, in service and job order.
func (s *Scheduler) due(ctx context.Context) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id FROM jobs WHERE status = 'pending' AND due_at <= ?
		ORDER BY service_id, seq`, s.now().UTC().Format(stamp))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// one runs, skips or retries one job.
func (s *Scheduler) one(ctx context.Context, id int64, st *Stats) error {
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	j, err := get(ctx, tx, id)
	if err != nil {
		return err
	}
	if j.Status != Pending {
		return nil // already handled
	}
	// An earlier job for the same service still waiting (it failed this
	// tick and will retry) holds this one back, so jobs run in order.
	var waiting int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*) FROM jobs WHERE service_id = ? AND seq < (SELECT seq FROM jobs WHERE id = ?)
		AND status = 'pending'`, j.Service.ID, j.ID).Scan(&waiting); err != nil {
		return err
	}
	if waiting > 0 {
		return nil
	}

	if j.Service.Status == lineup.Cancelled {
		st.Skipped++
		return finish(ctx, tx, j, Skipped, "service cancelled", now)
	}
	starts, err := j.Service.StartsAt()
	if err != nil {
		return err
	}
	if reason := tooLate(j, starts, now); reason != "" {
		st.Skipped++
		s.log().Warn("scheduler: job missed", "job", j.Key, "reason", reason)
		if _, err := alert.Raise(ctx, tx, "job-missed:"+j.Key, alert.JobMissed,
			fmt.Sprintf("%s: the %s was skipped: %s. It was due %s.", describe(j.Service), j.Kind, reason, local(j.DueAt)),
			now); err != nil {
			return err
		}
		return finish(ctx, tx, j, Skipped, "missed: "+reason, now)
	}

	run := s.Runs[j.Kind]
	if run == nil {
		return fmt.Errorf("scheduler: no run for %q jobs", j.Kind)
	}
	note, rerr := run(ctx, tx, j, now)
	if rerr != nil {
		tx.Rollback() // discard the job's work; it runs again or fails below
		return s.failed(ctx, j, rerr, now, st)
	}
	// A service added at short notice is late from the start; that is
	// no fault to alert about.
	if late := now.Sub(j.DueAt); late > Grace && !createdAfter(j.Service, j.DueAt) {
		s.log().Warn("scheduler: job ran late", "job", j.Key, "late", late.Round(time.Minute))
		if _, err := alert.Raise(ctx, tx, "job-late:"+j.Key, alert.JobLate,
			fmt.Sprintf("%s: the %s ran %s late. It was due %s.", describe(j.Service), j.Kind, lateBy(late), local(j.DueAt)),
			now); err != nil {
			return err
		}
	}
	st.Ran++
	s.log().Info("scheduler: job done", "job", j.Key, "note", note)
	return finish(ctx, tx, j, Done, note, now)
}

// createdAfter reports whether the service was made after a time.
func createdAfter(s lineup.Service, t time.Time) bool {
	c, err := time.Parse(stamp, s.CreatedAt)
	return err == nil && c.After(t)
}

// tooLate says why a due job is no longer useful, or "" if it should run.
func tooLate(j Job, starts, now time.Time) string {
	if !now.Before(starts) {
		return "the service had already started"
	}
	if j.Kind == Reminder && !now.Before(j.Due.Deadline) {
		return "the deadline had already passed"
	}
	return ""
}

func finish(ctx context.Context, tx *sql.Tx, j Job, status, note string, now time.Time) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE jobs SET status = ?, note = ?, ran_at = ?, attempts = attempts + 1
		WHERE id = ? AND status = 'pending'`, status, note, now.UTC().Format(stamp), j.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("scheduler: job %s changed while running", j.Key)
	}
	return tx.Commit()
}

// failed records a failed attempt. The job retries on the next tick,
// until MaxAttempts, when it is marked failed and the administrator is
// alerted (NFR-10).
func (s *Scheduler) failed(ctx context.Context, j Job, cause error, now time.Time, st *Stats) error {
	max := s.MaxAttempts
	if max <= 0 {
		max = 3
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	status := Pending
	if j.Attempts+1 >= max {
		status = Failed
		st.Failed++
		s.log().Error("scheduler: job failed", "job", j.Key, "attempts", j.Attempts+1, "err", cause)
		if _, err := alert.Raise(ctx, tx, "job-failed:"+j.Key, alert.JobFailed,
			fmt.Sprintf("%s: the %s failed after %d attempts: %v", describe(j.Service), j.Kind, j.Attempts+1, cause),
			now); err != nil {
			return err
		}
	} else {
		st.Retried++
		s.log().Warn("scheduler: job failed, will retry", "job", j.Key, "attempt", j.Attempts+1, "err", cause)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE jobs SET status = ?, attempts = attempts + 1, last_error = ? WHERE id = ? AND status = 'pending'`,
		status, cause.Error(), j.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// describe names a service for an alert, e.g. "Sun Jan 3, 2027, 1st service".
func describe(s lineup.Service) string {
	d, err := lineup.ParseDate(s.Date)
	if err != nil {
		return s.Date
	}
	if s.Format == "evening" {
		return d.Format("Mon Jan 2, 2006") + ", evening service"
	}
	return fmt.Sprintf("%s, %s service %d", d.Format("Mon Jan 2, 2006"), s.Format, s.ServiceNo)
}

func local(t time.Time) string { return t.In(lineup.Zone).Format("Mon Jan 2 3:04 pm MST") }

func lateBy(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%.0f hours", d.Hours())
	}
	return fmt.Sprintf("%.0f days", d.Hours()/24)
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier = roster.Querier

const jobCols = `SELECT j.id, j.key, j.kind, j.service_id, j.due_at, j.status, j.attempts,
	coalesce(j.last_error, ''), coalesce(j.ran_at, ''), coalesce(j.note, '') FROM jobs j`

func scan(r interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var sid int64 // loaded with the service by fill
	var due, ran string
	if err := r.Scan(&j.ID, &j.Key, &j.Kind, &sid, &due, &j.Status, &j.Attempts, &j.LastError, &ran, &j.Note); err != nil {
		return j, err
	}
	j.DueAt, _ = time.Parse(stamp, due)
	if ran != "" {
		j.RanAt, _ = time.Parse(stamp, ran)
	}
	return j, nil
}

// fill loads a job's service and its three due times (from the stored
// jobs, so they match what was planned).
func fill(ctx context.Context, q Querier, j *Job) error {
	var sid int64
	if err := q.QueryRowContext(ctx, `SELECT service_id FROM jobs WHERE id = ?`, j.ID).Scan(&sid); err != nil {
		return err
	}
	var err error
	if j.Service, err = lineup.GetService(ctx, q, sid); err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `SELECT kind, due_at FROM jobs WHERE service_id = ?`, sid)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k, due string
		if err := rows.Scan(&k, &due); err != nil {
			return err
		}
		t, _ := time.Parse(stamp, due)
		switch k {
		case Publish:
			j.Due.Publish = t
		case Reminder:
			j.Due.Reminder = t
		case Deadline:
			j.Due.Deadline = t
		}
	}
	return rows.Err()
}

func get(ctx context.Context, q Querier, id int64) (Job, error) {
	j, err := scan(q.QueryRowContext(ctx, jobCols+` WHERE j.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return j, fmt.Errorf("scheduler: job %d not found", id)
	}
	if err != nil {
		return j, err
	}
	return j, fill(ctx, q, &j)
}

// List returns the jobs of services from a date on, by service and
// order: what will run and when, without running anything (NFR-8).
func List(ctx context.Context, q Querier, fromDay string) ([]Job, error) {
	rows, err := q.QueryContext(ctx, jobCols+`
		JOIN services s ON s.id = j.service_id
		WHERE s.date >= ? ORDER BY s.date, s.format, s.service_no, j.seq`, fromDay)
	if err != nil {
		return nil, err
	}
	var js []Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		js = append(js, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range js {
		if err := fill(ctx, q, &js[i]); err != nil {
			return nil, err
		}
	}
	return js, nil
}
