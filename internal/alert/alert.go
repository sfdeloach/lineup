// Package alert records things the administrator must know about, shown
// in the app (NFR-10, in-app part): scheduled runs that were missed or
// ran late (NFR-7) and jobs that failed. Each cause has a key, so the
// same problem is raised once.
package alert

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Kinds.
const (
	JobLate   = "job-late"    // a scheduled job ran well after its time
	JobMissed = "job-missed"  // a scheduled job was too late to be useful and was skipped
	JobFailed = "job-failed"  // a scheduled job kept failing
	OfferLate = "offer-late"  // an offer tier went out well after its time
	Generate  = "generate"    // a calendar occasion's lineup couldn't be generated
	Evening   = "evening"     // an evening service needs the administrator (GEN-5, EVE-9)
	DayOfLead = "day-of-lead" // a service's day-of lead is unavailable for it (DAY-1)
	// SendFailed: messages that failed for good (NOT-9). Named by
	// recipient and kind of message only, never an address.
	SendFailed = "send-failed"
	// Packet: the fallback packet has nowhere to go (NFR-13).
	Packet = "packet"
	// Backups (NFR-3, NFR-10): a nightly backup failed, none has been
	// made for over a day, or a quarter's restore test is due. The
	// restore reminder's key names its quarter, so it is never pruned
	// (records.Prune).
	BackupFailed = "backup-failed"
	BackupMissed = "backup-missed"
	RestoreDue   = "restore-due"
)

const stamp = "2006-01-02T15:04:05Z"

// ErrNotFound is returned when acknowledging an alert that doesn't exist
// or is already acknowledged.
var ErrNotFound = errors.New("alert: no such open alert")

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Alert is one alert.
type Alert struct {
	ID        int64
	Key       string
	Kind      string
	Message   string
	CreatedAt time.Time
	// Set once acknowledged (Recent only).
	AckedAt time.Time
	AckedBy string
}

// KindName names an alert kind for the administrator.
func KindName(kind string) string {
	switch kind {
	case JobLate:
		return "Scheduled jobs that ran late"
	case JobMissed:
		return "Scheduled jobs skipped"
	case JobFailed:
		return "Scheduled jobs that failed"
	case OfferLate:
		return "Offers sent late"
	case Generate:
		return "Lineups not generated"
	case Evening:
		return "Evening services"
	case DayOfLead:
		return "Day-of leads"
	case SendFailed:
		return "Messages not sent"
	case Packet:
		return "Fallback packet"
	case BackupFailed:
		return "Backups that failed"
	case BackupMissed:
		return "Backups not made"
	case RestoreDue:
		return "Restore tests due"
	case "officer-deactivated":
		return "Officers deactivated"
	}
	return kind
}

// Raise records an alert. An alert with the same key is not raised
// again, even once acknowledged; Raise then returns false.
func Raise(ctx context.Context, q Querier, key, kind, message string, now time.Time) (bool, error) {
	res, err := q.ExecContext(ctx, `
		INSERT INTO alerts (key, kind, message, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (key) DO NOTHING`, key, kind, message, now.UTC().Format(stamp))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Open returns the alerts not yet acknowledged, oldest first.
func Open(ctx context.Context, q Querier) ([]Alert, error) {
	return list(ctx, q, `WHERE acknowledged_at IS NULL ORDER BY id`)
}

// Recent returns the latest acknowledged alerts, newest first.
func Recent(ctx context.Context, q Querier, limit int) ([]Alert, error) {
	return list(ctx, q, `WHERE acknowledged_at IS NOT NULL ORDER BY acknowledged_at DESC, id DESC LIMIT ?`, limit)
}

// Unemailed returns the open alerts no digest has listed yet, oldest
// first (NFR-10).
func Unemailed(ctx context.Context, q Querier) ([]Alert, error) {
	return list(ctx, q, `WHERE acknowledged_at IS NULL AND emailed_at IS NULL ORDER BY id`)
}

// OpenOf returns the alerts with these IDs that are still open, oldest
// first.
func OpenOf(ctx context.Context, q Querier, ids []int64) ([]Alert, error) {
	open, err := Open(ctx, q)
	if err != nil {
		return nil, err
	}
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []Alert
	for _, a := range open {
		if want[a.ID] {
			out = append(out, a)
		}
	}
	return out, nil
}

// MarkEmailed records that a digest lists these alerts.
func MarkEmailed(ctx context.Context, q Querier, ids []int64, now time.Time) error {
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `UPDATE alerts SET emailed_at = ? WHERE id = ? AND emailed_at IS NULL`,
			now.UTC().Format(stamp), id); err != nil {
			return err
		}
	}
	return nil
}

func list(ctx context.Context, q Querier, where string, args ...any) ([]Alert, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, key, kind, message, created_at, coalesce(acknowledged_at, ''), coalesce(acknowledged_by, '')
		FROM alerts `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var as []Alert
	for rows.Next() {
		var a Alert
		var created, acked string
		if err := rows.Scan(&a.ID, &a.Key, &a.Kind, &a.Message, &created, &acked, &a.AckedBy); err != nil {
			return nil, err
		}
		a.CreatedAt, _ = time.Parse(stamp, created)
		if acked != "" {
			a.AckedAt, _ = time.Parse(stamp, acked)
		}
		as = append(as, a)
	}
	return as, rows.Err()
}

// Ack marks an open alert as seen. by is the actor.
func Ack(ctx context.Context, q Querier, id int64, by string, now time.Time) error {
	res, err := q.ExecContext(ctx, `
		UPDATE alerts SET acknowledged_at = ?, acknowledged_by = ?
		WHERE id = ? AND acknowledged_at IS NULL`, now.UTC().Format(stamp), by, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AckKind marks every open alert of one kind as seen. It returns how
// many.
func AckKind(ctx context.Context, q Querier, kind, by string, now time.Time) (int, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE alerts SET acknowledged_at = ?, acknowledged_by = ?
		WHERE kind = ? AND acknowledged_at IS NULL`, now.UTC().Format(stamp), by, kind)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// AckKey marks the open alerts whose keys start with prefix as seen,
// such as when the administrator has dealt with their cause. It returns
// how many.
func AckKey(ctx context.Context, q Querier, prefix, by string, now time.Time) (int, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE alerts SET acknowledged_at = ?, acknowledged_by = ?
		WHERE substr(key, 1, length(?)) = ? AND acknowledged_at IS NULL`, now.UTC().Format(stamp), by, prefix, prefix)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
