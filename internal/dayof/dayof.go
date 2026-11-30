// Package dayof keeps each service's day-of lead (DAY-1): a default man,
// changeable service by service. The lead is the one who checks men in
// and works the standby list on the day (DAY-2, STB-6), and the one a
// man releasing after the deadline is asked to phone (CRC-7).
package dayof

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/sfdeloach/lineup/internal/person"
)

var (
	// ErrNoLead is returned when a service has no active day-of lead.
	ErrNoLead = errors.New("dayof: no day-of lead set")
	// ErrNoService is returned for a service that doesn't exist.
	ErrNoService = errors.New("dayof: service not found")
)

// SetDefault makes an officer the default day-of lead. The database
// refuses anyone but an active officer.
func SetDefault(ctx context.Context, q person.Querier, officerID int64) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO day_of_lead_default (id, officer_id) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET officer_id = excluded.officer_id`, officerID)
	if err != nil {
		return fmt.Errorf("set default day-of lead: %w", err)
	}
	return nil
}

// ClearDefault leaves no default day-of lead, such as when the default
// man is deactivated (OFF-3). Services with a lead of their own keep him.
func ClearDefault(ctx context.Context, q person.Querier) error {
	_, err := q.ExecContext(ctx, `DELETE FROM day_of_lead_default`)
	return err
}

// Default returns the default day-of lead's officer ID, or 0 when none
// is set. He may since have been deactivated.
func Default(ctx context.Context, q person.Querier) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT officer_id FROM day_of_lead_default WHERE id = 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// Own returns the officer ID of a service's own lead, or 0 when it uses
// the default.
func Own(ctx context.Context, q person.Querier, serviceID int64) (int64, error) {
	var id sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT day_of_lead_id FROM services WHERE id = ?`, serviceID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoService
	}
	return id.Int64, err
}

// SetForService gives one service its own day-of lead, in place of the
// default. The database refuses anyone but an active officer.
func SetForService(ctx context.Context, q person.Querier, serviceID, officerID int64) error {
	return setService(ctx, q, serviceID, officerID)
}

// ClearForService returns a service to the default lead.
func ClearForService(ctx context.Context, q person.Querier, serviceID int64) error {
	return setService(ctx, q, serviceID, nil)
}

func setService(ctx context.Context, q person.Querier, serviceID int64, officerID any) error {
	res, err := q.ExecContext(ctx, `UPDATE services SET day_of_lead_id = ? WHERE id = ?`, officerID, serviceID)
	if err != nil {
		return fmt.Errorf("set day-of lead for service %d: %w", serviceID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoService
	}
	return nil
}

// Lead returns a service's day-of lead: its own if set, otherwise the
// default. It returns ErrNoLead when there is none, or when the lead has
// since been deactivated.
func Lead(ctx context.Context, q person.Querier, serviceID int64) (person.Person, error) {
	var id sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT coalesce(s.day_of_lead_id, (SELECT officer_id FROM day_of_lead_default WHERE id = 1))
		FROM services s WHERE s.id = ?`, serviceID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return person.Person{}, ErrNoService
	}
	if err != nil {
		return person.Person{}, err
	}
	if !id.Valid {
		return person.Person{}, ErrNoLead
	}
	p, err := person.Lookup(ctx, q, person.OfficerRef(id.Int64))
	if err != nil {
		return p, err
	}
	if !p.Active {
		return person.Person{}, fmt.Errorf("%w: %s is inactive", ErrNoLead, p.Name)
	}
	return p, nil
}
