// Package standby keeps each service's standby volunteers (STB-1 to
// STB-5): men who offer to serve if a position opens. They get the first
// offer on a release (CRC-3, CRC-4), and the day-of lead and the
// administrator see them in sign-up order (STB-6).
package standby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/unavail"
)

var (
	// ErrFull is returned when the service's standby list is at its cap (STB-3).
	ErrFull = errors.New("standby: the standby list is full")
	// ErrServing is returned for a man already serving in the service.
	ErrServing = errors.New("standby: already serving in this service")
	// ErrIneligible is returned for a man who may not stand by for this
	// service: inactive, a TE (morning), or not an RE (evening).
	ErrIneligible = errors.New("standby: not eligible to stand by for this service")
	// ErrAlready is returned when he is already on the list.
	ErrAlready = errors.New("standby: already on the standby list")
	// ErrNotOnList is returned when withdrawing a man who isn't on it.
	ErrNotOnList = errors.New("standby: not on the standby list")
	// ErrClosed is returned when the service has started, is cancelled,
	// or isn't published yet.
	ErrClosed = errors.New("standby: sign-up is closed for this service")
)

// Cap is the most standby volunteers a service takes (STB-3).
func Cap(format string) int {
	if format == "evening" {
		return 2
	}
	return 3
}

// Target is how many standby volunteers a service should have (STB-4).
func Target(format string) int {
	if format == "evening" {
		return 1
	}
	return 2
}

// Eligible reports whether an officer may stand by for a service of this
// format (STB-1, OFF-2, OFF-4): active, and an RE or deacon for morning,
// an RE for evening.
func Eligible(o officer.Officer, format string) bool {
	if !o.Active {
		return false
	}
	if format == "evening" {
		return o.Office == officer.RE
	}
	return o.Office == officer.RE || o.Office == officer.Deacon
}

// Entry is one man on a standby list.
type Entry struct {
	Officer  officer.Officer
	JoinedAt time.Time
}

const stamp = "2006-01-02T15:04:05Z"

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Serving reports whether an officer holds a position in a service.
func Serving(ctx context.Context, q Querier, serviceID, officerID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM assignments
		WHERE service_id = ? AND officer_id = ? AND state IN ('assigned', 'confirmed')`,
		serviceID, officerID).Scan(&n)
	return n > 0, err
}

// CanJoin says why an officer can't join a service's standby list now,
// or returns nil if he can.
func CanJoin(ctx context.Context, q Querier, s lineup.Service, o officer.Officer, now time.Time) error {
	if s.Status != lineup.Published {
		return ErrClosed
	}
	starts, err := s.StartsAt()
	if err != nil {
		return err
	}
	if !now.Before(starts) {
		return ErrClosed
	}
	if !Eligible(o, s.Format) {
		return ErrIneligible
	}
	if serving, err := Serving(ctx, q, s.ID, o.ID); err != nil {
		return err
	} else if serving {
		return ErrServing
	}
	if away, err := unavail.Unavailable(ctx, q, o.ID, s.Date, s.Slot()); err != nil {
		return err
	} else if away {
		return unavail.ErrUnavailable // OFF-7
	}
	var on, count int
	if err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(officer_id = ?), 0)
		FROM standby WHERE service_id = ?`, o.ID, s.ID).Scan(&count, &on); err != nil {
		return err
	}
	if on > 0 {
		return ErrAlready
	}
	if count >= Cap(s.Format) {
		return ErrFull
	}
	return nil
}

// Join adds an officer to a service's standby list. Call it inside a
// write transaction, so the cap holds against concurrent sign-ups
// (STB-3; the database takes the write lock at BEGIN).
func Join(ctx context.Context, tx *sql.Tx, serviceID, officerID int64, now time.Time) error {
	s, err := lineup.GetService(ctx, tx, serviceID)
	if err != nil {
		return err
	}
	o, err := officer.Get(ctx, tx, officerID)
	if err != nil {
		return err
	}
	if err := CanJoin(ctx, tx, s, o, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, ?)`,
		serviceID, officerID, now.UTC().Format(stamp)); err != nil {
		return fmt.Errorf("standby: join: %w", err)
	}
	return nil
}

// Withdraw takes an officer off a service's standby list (STB-2). It is
// also how a man leaves the list when he claims a position.
func Withdraw(ctx context.Context, q Querier, serviceID, officerID int64) error {
	res, err := q.ExecContext(ctx, `DELETE FROM standby WHERE service_id = ? AND officer_id = ?`, serviceID, officerID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotOnList
	}
	return nil
}

// On reports whether an officer is on a service's standby list.
func On(ctx context.Context, q Querier, serviceID, officerID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM standby WHERE service_id = ? AND officer_id = ?`,
		serviceID, officerID).Scan(&n)
	return n > 0, err
}

// List returns a service's standby volunteers in sign-up order (STB-6).
func List(ctx context.Context, q Querier, serviceID int64) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `SELECT officer_id, joined_at FROM standby
		WHERE service_id = ? ORDER BY joined_at, id`, serviceID)
	if err != nil {
		return nil, err
	}
	type row struct {
		id     int64
		joined string
	}
	var rs []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.joined); err != nil {
			rows.Close()
			return nil, err
		}
		rs = append(rs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	es := make([]Entry, 0, len(rs))
	for _, r := range rs {
		o, err := officer.Get(ctx, q, r.id)
		if err != nil {
			return nil, err
		}
		t, err := time.Parse(stamp, r.joined)
		if err != nil {
			return nil, err
		}
		es = append(es, Entry{Officer: o, JoinedAt: t})
	}
	return es, nil
}
