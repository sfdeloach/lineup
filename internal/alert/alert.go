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
	rows, err := q.QueryContext(ctx, `
		SELECT id, key, kind, message, created_at FROM alerts
		WHERE acknowledged_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var as []Alert
	for rows.Next() {
		var a Alert
		var created string
		if err := rows.Scan(&a.ID, &a.Key, &a.Kind, &a.Message, &created); err != nil {
			return nil, err
		}
		a.CreatedAt, _ = time.Parse(stamp, created)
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
