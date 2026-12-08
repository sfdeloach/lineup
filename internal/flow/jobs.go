package flow

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/records"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Jobs is what each scheduled job does (GEN-4, NOT-2, NOT-3, REC-1,
// NOT-11). The scheduler runs each inside the transaction that marks it
// done, so its changes and its messages are saved together or not at all.
func Jobs() map[string]scheduler.Run {
	return map[string]scheduler.Run{
		scheduler.Publish:  publishJob,
		scheduler.Reminder: reminderJob,
		scheduler.Deadline: deadlineJob,
	}
}

// publishJob publishes a service automatically (GEN-4). A service
// already published by hand is left as it is. An evening service with
// nothing entered is held back, with an alert (GEN-5). Once every service on the
// date is done, viewers get the day's lineup (NOT-11).
func publishJob(ctx context.Context, tx *sql.Tx, j scheduler.Job, now time.Time) (string, error) {
	s, err := lineup.GetService(ctx, tx, j.Service.ID)
	if err != nil {
		return "", err
	}
	var notes []string
	if s.Status == lineup.Published {
		notes = append(notes, "already published")
	} else if held, err := holdEvening(ctx, tx, s, now); err != nil || held {
		// GEN-5: held back; entering the preacher and TEs publishes it.
		return "held: the preacher and TEs present aren't entered", err
	} else {
		n, err := PublishService(ctx, tx, s, now)
		if err != nil {
			return "", err
		}
		notes = append(notes, fmt.Sprintf("published; queued %d notices", n))
	}
	note, err := afterDay(ctx, tx, s, scheduler.Publish, now, notice.KindPublished)
	return joinNotes(notes, note), err
}

// reminderJob reminds each man who hasn't confirmed (NOT-2).
func reminderJob(ctx context.Context, tx *sql.Tx, j scheduler.Job, now time.Time) (string, error) {
	s, err := lineup.GetService(ctx, tx, j.Service.ID)
	if err != nil {
		return "", err
	}
	if s.Status != lineup.Published {
		return "not published; no reminders", nil
	}
	as, err := lineup.Assignments(ctx, tx, s.ID)
	if err != nil {
		return "", err
	}
	n := 0
	for _, a := range as {
		if a.State != lineup.Assigned {
			continue
		}
		ok, err := notice.EnqueueReminder(ctx, tx, a, now)
		if err != nil {
			return "", err
		}
		if ok {
			n++
		}
	}
	return fmt.Sprintf("queued %d reminders", n), nil
}

// deadlineJob freezes the lineup (REC-1). Once every service on the date
// has reached its deadline, administrators get the summary (NOT-3) and
// viewers the final lineup (NOT-11).
func deadlineJob(ctx context.Context, tx *sql.Tx, j scheduler.Job, now time.Time) (string, error) {
	s, err := lineup.GetService(ctx, tx, j.Service.ID)
	if err != nil {
		return "", err
	}
	var notes []string
	switch {
	case s.Format == "evening" && s.Status == lineup.Draft:
		// Held for want of the preacher and TEs (GEN-5): nothing to freeze
		// or report yet. Entering them publishes and freezes it, and sends
		// the frozen lineup then (EnterEvening).
		return "held: not published; not frozen", nil
	case s.Status != lineup.Published:
		notes = append(notes, "not published; not frozen")
	case s.Frozen():
		notes = append(notes, "already frozen")
	default:
		if err := freeze(ctx, tx, s.ID, now); err != nil {
			return "", err
		}
		closed, err := offer.Close(ctx, tx, s.ID, "frozen at the deadline", now)
		if err != nil {
			return "", err
		}
		notes = append(notes, fmt.Sprintf("frozen; closed %d open offers", closed))
	}
	note, err := afterDay(ctx, tx, s, scheduler.Deadline, now, notice.KindSummary, notice.KindFrozen)
	return joinNotes(notes, note), err
}

const stamp = "2006-01-02T15:04:05Z"

// freeze marks a service's lineup frozen (REC-1). Claims and offers stop
// (lineup.Claim, offer.Sweep), and a later release goes to the
// administrators and the day-of lead (CRC-7).
func freeze(ctx context.Context, tx *sql.Tx, serviceID int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE services SET frozen_at = ? WHERE id = ? AND frozen_at IS NULL`,
		now.UTC().Format(stamp), serviceID)
	return err
}

// afterDay queues a day's notices once no other service on the same date
// still has this kind of job waiting, so the services on one date share
// one message per person. After publishing, that includes the standby
// invitations (STB-1). It returns a note on what it queued.
func afterDay(ctx context.Context, tx *sql.Tx, s lineup.Service, kind string, now time.Time, notices ...string) (string, error) {
	var waiting int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*) FROM jobs j JOIN services v ON v.id = j.service_id
		WHERE v.date = ? AND v.id <> ? AND j.kind = ? AND j.status = 'pending'`,
		s.Date, s.ID, kind).Scan(&waiting); err != nil {
		return "", err
	}
	if waiting > 0 {
		return "", nil // the last service on the date sends them
	}
	var notes []string
	for _, k := range notices {
		n, err := notice.EnqueueDay(ctx, tx, k, s.Date, now)
		if err != nil {
			return "", err
		}
		notes = append(notes, fmt.Sprintf("queued %d %s", n, k))
	}
	// The fallback packet follows each date's publishing and freezing (NFR-13).
	reason := notice.PacketPublish
	if kind == scheduler.Deadline {
		reason = notice.PacketFreeze
	}
	if kind == scheduler.Publish || kind == scheduler.Deadline {
		if err := queuePacket(ctx, tx, reason, s.Date, now); err != nil {
			return "", err
		}
	}
	if kind == scheduler.Publish {
		// Once the whole date is published, invite standby volunteers (STB-1).
		n, err := notice.EnqueueStandbyInvites(ctx, tx, s.Date, now)
		if err != nil {
			return "", err
		}
		notes = append(notes, fmt.Sprintf("queued %d %s", n, notice.KindStandbyInvite))
	}
	return strings.Join(notes, ", "), nil
}

func joinNotes(notes []string, more string) string {
	if more != "" {
		notes = append(notes, more)
	}
	return strings.Join(notes, "; ")
}

// Sweep returns what the scheduler does on every tick after its jobs:
// open positions whose next tier is due are offered to it (CRC-3 to
// CRC-6), audit entries older than the audit_months setting are deleted
// (ACC-8), evening services not entered are reminded (GEN-5), the REs
// who served in evening services whose day has ended move to the back
// of the rotation order (EVE-4), check-in marks from earlier days are
// deleted (DAY-5), and unavailability that has ended is deleted (OFF-7). The fallback packet goes out if a week has passed
// since the last one (NFR-13). Lineups and departed people's contact
// details are deleted records_days on (REC-2, REC-3), and a missing
// backup or a quarter's restore test raises an alert (NFR-3, NFR-10).
//
// Whatever it moves on or deletes is logged as counts, only when there
// is something to count, so the minute-by-minute sweep stays quiet.
// log may be nil.
func Sweep(d *sql.DB, log *slog.Logger) func(ctx context.Context, now time.Time) error {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(ctx context.Context, now time.Time) error {
		st, err := offer.Sweep(ctx, d, now)
		if err != nil {
			return err
		}
		if st.Moved+st.Closed > 0 {
			log.Info("sweep: offers", "moved", st.Moved, "closed", st.Closed)
		}
		set, err := settings.Load(ctx, d)
		if err != nil {
			return err
		}
		n, err := audit.Prune(ctx, d, set.AuditMonths, now)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("sweep: audit entries deleted", "count", n, "months", set.AuditMonths)
		}
		if err := eveningSweep(ctx, d, now); err != nil {
			return err
		}
		if err := alertFailedSends(ctx, d, now); err != nil {
			return err
		}
		if err := alertDigest(ctx, d, now); err != nil {
			return err
		}
		if err := packetWeekly(ctx, d, now); err != nil {
			return err
		}
		if err := auth.Prune(ctx, d, now); err != nil { // ACC-9
			return err
		}
		p, err := records.Prune(ctx, d, set.RecordsDays, now) // REC-2
		if err != nil {
			return err
		}
		if p != (records.Pruned{}) {
			log.Info("sweep: records deleted", "services", p.Services, "evenings", p.Evenings,
				"messages", p.Messages, "alerts", p.Alerts, "backups", p.Backups, "days", set.RecordsDays)
		}
		f, err := records.ForgetContacts(ctx, d, set.RecordsDays, now) // REC-3
		if err != nil {
			return err
		}
		if f > 0 {
			log.Info("sweep: departed people's contact details deleted", "count", f, "days", set.RecordsDays)
		}
		if err := backupAlerts(ctx, d, now); err != nil { // NFR-3, NFR-10
			return err
		}
		today := now.In(lineup.Zone).Format(lineup.DateLayout)
		// After eveningSweep, which counts the evening marks (DAY-5).
		c, err := checkin.Prune(ctx, d, today)
		if err != nil {
			return err
		}
		if c > 0 {
			log.Info("sweep: check-in marks deleted", "count", c)
		}
		u, err := unavail.Prune(ctx, d, today)
		if err != nil {
			return err
		}
		if u > 0 {
			log.Info("sweep: ended unavailability deleted", "count", u)
		}
		return nil
	}
}
