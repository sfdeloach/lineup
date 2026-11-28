// Package lineup generates service lineups and records changes to
// their assignments.
package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // embed time-zone data so Eastern time works on any host (CAL-7)

	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/roster"
)

// DateLayout is how service dates are written and stored.
const DateLayout = "2006-01-02"

// TimeLayout is how service start times are written and stored.
const TimeLayout = "15:04"

// Zone is the church's time zone; all service times are local to it (CAL-7).
var Zone = mustLoad("America/New_York")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// Assignment states (CRC-1).
const (
	Assigned  = "assigned" // assigned, not yet confirmed
	Confirmed = "confirmed"
	Open      = "open"
	Cancelled = "cancelled"
)

// Service statuses.
const (
	Draft     = "draft"
	Published = "published"
	// Cancelled (shared with the assignment state) marks a cancelled service.
)

// ActorSystem marks changes Lineup makes on its own.
const ActorSystem = "system"

// OfficerActor marks a change an officer made himself.
func OfficerActor(officerID int64) string { return person.OfficerRef(officerID).String() }

// Actor marks a change made by any person, officer or staff.
func Actor(p person.Ref) string { return p.String() }

var (
	// ErrServiceExists is returned when generating a service that already exists.
	ErrServiceExists = errors.New("lineup: service already exists")
	// ErrNotFound is returned when no service or assignment matches.
	ErrNotFound = errors.New("lineup: not found")
)

// Service is one service: a date, a format and a service number.
type Service struct {
	ID         int64
	Date       string // YYYY-MM-DD
	StartTime  string // HH:MM, local (Zone)
	Format     string
	ServiceNo  int
	DeaconTeam string
	Status     string
	FrozenAt   string // UTC, when the lineup froze at the deadline (REC-1); "" before
}

// Frozen reports whether the lineup has frozen (REC-1).
func (s Service) Frozen() bool { return s.FrozenAt != "" }

// StartsAt is the moment the service begins.
func (s Service) StartsAt() (time.Time, error) {
	if s.StartTime == "" {
		return time.Time{}, fmt.Errorf("service %d has no start time", s.ID)
	}
	return time.ParseInLocation(DateLayout+" "+TimeLayout, s.Date+" "+s.StartTime, Zone)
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

// DefaultMorningTimes are the start times of the 1st and 2nd morning
// services on a communion Sunday.
var DefaultMorningTimes = []string{"09:30", "11:00"}

// GenerateMorning creates one morning service for each start time in
// times (the 1st service first), each built from the base roster for
// that month's deacon team and that service's list (GEN-1), never from
// an earlier lineup. Positions that are vacant in the base roster, or
// held by an officer who is no longer active, start open (OFF-6, OFF-2).
// Every assignment starts unconfirmed.
//
// It is all or nothing, and refuses a date that already has morning
// services (ErrServiceExists).
func GenerateMorning(ctx context.Context, d *sql.DB, date time.Time, times []string) ([]Service, error) {
	if len(times) < 1 || len(times) > 2 {
		return nil, fmt.Errorf("lineup: %d morning services; base rosters have 1st and 2nd service lists", len(times))
	}
	for _, t := range times {
		if _, err := time.Parse(TimeLayout, t); err != nil || len(t) != 5 {
			return nil, fmt.Errorf("lineup: start time %q: want HH:MM", t)
		}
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
	for i, start := range times {
		no := i + 1
		res, err := tx.ExecContext(ctx, `
			INSERT INTO services (date, start_time, format, service_no, deacon_team)
			VALUES (?, ?, 'morning', ?, ?)`, day, start, no, team)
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
		out = append(out, Service{ID: sid, Date: day, StartTime: start, Format: "morning",
			ServiceNo: no, DeaconTeam: team, Status: Draft})
	}
	return out, tx.Commit()
}

// recordEvent records one assignment change (CRC-1). officerID is the
// man concerned: the holder after an assignment or confirmation, the man
// who let it go after a release.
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

const serviceCols = `SELECT id, date, coalesce(start_time, ''), format, service_no, deacon_team, status,
	coalesce(frozen_at, '') FROM services`

func scanService(s interface{ Scan(...any) error }) (Service, error) {
	var v Service
	err := s.Scan(&v.ID, &v.Date, &v.StartTime, &v.Format, &v.ServiceNo, &v.DeaconTeam, &v.Status, &v.FrozenAt)
	return v, err
}

// GetService returns one service by ID.
func GetService(ctx context.Context, q roster.Querier, id int64) (Service, error) {
	s, err := scanService(q.QueryRowContext(ctx, serviceCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// Services returns the services on a date, in service order.
func Services(ctx context.Context, q roster.Querier, day string) ([]Service, error) {
	rows, err := q.QueryContext(ctx, serviceCols+` WHERE date = ? ORDER BY format, service_no`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ss []Service
	for rows.Next() {
		s, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		ss = append(ss, s)
	}
	return ss, rows.Err()
}

// UpcomingServices returns services on or after a date, by date and service.
func UpcomingServices(ctx context.Context, q roster.Querier, fromDay string) ([]Service, error) {
	rows, err := q.QueryContext(ctx, serviceCols+` WHERE date >= ? ORDER BY date, format, service_no`, fromDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ss []Service
	for rows.Next() {
		s, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		ss = append(ss, s)
	}
	return ss, rows.Err()
}

const assignmentCols = `
	SELECT a.id, a.service_id, p.id, p.format, p.code, p.side, coalesce(p.number, 0), p.bread, p.wine,
	       coalesce(a.officer_id, 0), coalesce(o.name, ''), a.state, a.updated_at, a.updated_by
	FROM assignments a
	JOIN positions p ON p.id = a.position_id
	LEFT JOIN officers o ON o.id = a.officer_id`

func scanAssignment(s interface{ Scan(...any) error }) (Assignment, error) {
	var a Assignment
	p := &a.Position
	err := s.Scan(&a.ID, &a.ServiceID, &p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Bread, &p.Wine,
		&a.OfficerID, &a.Name, &a.State, &a.UpdatedAt, &a.UpdatedBy)
	return a, err
}

// GetAssignment returns one assignment by ID.
func GetAssignment(ctx context.Context, q roster.Querier, id int64) (Assignment, error) {
	a, err := scanAssignment(q.QueryRowContext(ctx, assignmentCols+` WHERE a.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// Assignments returns a service's lineup in position order.
func Assignments(ctx context.Context, q roster.Querier, serviceID int64) ([]Assignment, error) {
	rows, err := q.QueryContext(ctx, assignmentCols+` WHERE a.service_id = ? ORDER BY p.sort`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var as []Assignment
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		as = append(as, a)
	}
	return as, rows.Err()
}
