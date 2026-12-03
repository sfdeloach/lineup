// Package checkin keeps the day-of check-in marks (DAY-2, DAY-5): one
// mark, "here", per man per service, set and cleared on the service day
// by the day-of lead or an administrator. A mark isn't part of the
// lineup's history; the daily sweep deletes it after the service day.
// The rotation counts a checked-in RE as having served (EVE-4).
package checkin

import (
	"context"
	"database/sql"
	"time"
)

const stamp = "2006-01-02T15:04:05Z"

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Mark marks a man here for a service. Marking him again keeps the
// first mark.
func Mark(ctx context.Context, q Querier, serviceID, officerID int64, by string, now time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO check_ins (service_id, officer_id, at, by)
		VALUES (?, ?, ?, ?) ON CONFLICT (service_id, officer_id) DO NOTHING`,
		serviceID, officerID, now.UTC().Format(stamp), by)
	return err
}

// Clear takes a man's mark away. Clearing a man not marked does nothing.
func Clear(ctx context.Context, q Querier, serviceID, officerID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM check_ins WHERE service_id = ? AND officer_id = ?`,
		serviceID, officerID)
	return err
}

// ForService returns the men marked here for a service, by officer ID.
func ForService(ctx context.Context, q Querier, serviceID int64) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT officer_id FROM check_ins WHERE service_id = ?`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	here := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		here[id] = true
	}
	return here, rows.Err()
}

// Any reports whether anyone was marked here for a service.
func Any(ctx context.Context, q Querier, serviceID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM check_ins WHERE service_id = ?`, serviceID).Scan(&n)
	return n > 0, err
}

// Prune deletes the marks of services dated before today (YYYY-MM-DD,
// Eastern), keeping only the day of the service (DAY-5). A published
// evening service's marks stay until the rotation has counted them
// (EVE-4), which the same sweep does first. It returns how many.
func Prune(ctx context.Context, q Querier, today string) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM check_ins WHERE service_id IN (
		SELECT id FROM services WHERE date < ?
		AND NOT (format = 'evening' AND status = 'published' AND rotated_at IS NULL))`, today)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
