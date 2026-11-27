// Package lineup generates service lineups and records changes to
// their assignments.
package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/roster"
)

// DateLayout is how service dates are written and stored.
const DateLayout = "2006-01-02"

// Assignment states (CRC-1).
const (
	Assigned  = "assigned" // assigned, not yet confirmed
	Confirmed = "confirmed"
	Open      = "open"
	Cancelled = "cancelled"
)

// ActorSystem marks changes Lineup makes on its own.
const ActorSystem = "system"

// ErrServiceExists is returned when generating a service that already exists.
var ErrServiceExists = errors.New("lineup: service already exists")

// Service is one service: a date, a format and a service number.
type Service struct {
	ID         int64
	Date       string // YYYY-MM-DD
	Format     string
	ServiceNo  int
	DeaconTeam string
	Status     string
}

// Assignment is one position in one service.
type Assignment struct {
	ID        int64
	ServiceID int64
	Position  roster.Position
	OfficerID int64 // 0 when open
	Name      string
	State     string
	UpdatedAt string
	UpdatedBy string
}

// DeaconTeam is the deacon team on duty for a date: Team A in odd
// months, Team B in even months, always by the actual service date
// (SPEC §5, CAL-6).
func DeaconTeam(date time.Time) string {
	if date.Month()%2 == 1 {
		return "A"
	}
	return "B"
}

// ParseDate parses a YYYY-MM-DD service date.
func ParseDate(s string) (time.Time, error) {
	t, err := time.Parse(DateLayout, s)
	if err != nil {
		return t, fmt.Errorf("date %q: want YYYY-MM-DD", s)
	}
	return t, nil
}

// MorningServices is the number of morning services on a communion
// Sunday (SPEC §1.1). Maundy Thursday has one (GEN-3, not built yet).
const MorningServices = 2

// GenerateMorning creates the morning services for date, each built from
// the base roster for that month's deacon team and that service's list
// (GEN-1), never from an earlier lineup. Positions that are vacant in
// the base roster, or held by an officer who is no longer active, start
// open (OFF-6, OFF-2). Every assignment starts unconfirmed.
//
// It is all or nothing, and refuses a date that already has morning
// services (ErrServiceExists).
func GenerateMorning(ctx context.Context, d *sql.DB, date time.Time, services int) ([]Service, error) {
	if services < 1 || services > 2 {
		return nil, fmt.Errorf("lineup: %d morning services; base rosters have 1st and 2nd service lists", services)
	}
	team := DeaconTeam(date)
	day := date.Format(DateLayout)

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM services WHERE date = ? AND format = 'morning'`, day).Scan(&exists); err != nil {
		return nil, err
	}
	if exists > 0 {
		return nil, fmt.Errorf("%w: morning %s", ErrServiceExists, day)
	}

	var out []Service
	for no := 1; no <= services; no++ {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO services (date, format, service_no, deacon_team) VALUES (?, 'morning', ?, ?)`,
			day, no, team)
		if err != nil {
			return nil, err
		}
		sid, _ := res.LastInsertId()

		entries, err := roster.List(ctx, tx, team, no)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			state, who := Assigned, any(e.OfficerID)
			if e.OfficerID == 0 {
				state, who = Open, nil
			}
			res, err := tx.ExecContext(ctx, `
				INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
				VALUES (?, ?, ?, ?, ?)`, sid, e.Position.ID, who, state, ActorSystem)
			if err != nil {
				return nil, fmt.Errorf("service %d %s: %w", no, e.Position.Code, err)
			}
			aid, _ := res.LastInsertId()
			if err := recordEvent(ctx, tx, aid, "", state, e.OfficerID, ActorSystem); err != nil {
				return nil, err
			}
		}
		out = append(out, Service{ID: sid, Date: day, Format: "morning", ServiceNo: no, DeaconTeam: team, Status: "draft"})
	}
	return out, tx.Commit()
}

func recordEvent(ctx context.Context, tx *sql.Tx, assignmentID int64, from, to string, officerID int64, actor string) error {
	var f, o any
	if from != "" {
		f = from
	}
	if officerID != 0 {
		o = officerID
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO assignment_events (assignment_id, from_state, to_state, officer_id, actor)
		VALUES (?, ?, ?, ?, ?)`, assignmentID, f, to, o, actor)
	return err
}

// Services returns the services on a date, in service order.
func Services(ctx context.Context, q roster.Querier, day string) ([]Service, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, date, format, service_no, deacon_team, status
		FROM services WHERE date = ? ORDER BY format, service_no`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ss []Service
	for rows.Next() {
		var s Service
		if err := rows.Scan(&s.ID, &s.Date, &s.Format, &s.ServiceNo, &s.DeaconTeam, &s.Status); err != nil {
			return nil, err
		}
		ss = append(ss, s)
	}
	return ss, rows.Err()
}

// Assignments returns a service's lineup in position order.
func Assignments(ctx context.Context, q roster.Querier, serviceID int64) ([]Assignment, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT a.id, a.service_id, p.id, p.format, p.code, p.side, coalesce(p.number, 0), p.bread, p.wine,
		       coalesce(a.officer_id, 0), coalesce(o.name, ''), a.state, a.updated_at, a.updated_by
		FROM assignments a
		JOIN positions p ON p.id = a.position_id
		LEFT JOIN officers o ON o.id = a.officer_id
		WHERE a.service_id = ?
		ORDER BY p.sort`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var as []Assignment
	for rows.Next() {
		var a Assignment
		p := &a.Position
		if err := rows.Scan(&a.ID, &a.ServiceID, &p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Bread, &p.Wine,
			&a.OfficerID, &a.Name, &a.State, &a.UpdatedAt, &a.UpdatedBy); err != nil {
			return nil, err
		}
		as = append(as, a)
	}
	return as, rows.Err()
}
