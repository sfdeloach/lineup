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
	"github.com/sfdeloach/lineup/internal/unavail"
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
	Occasion   string // the calendar occasion it was generated for; "" if made by hand
	CreatedAt  string // UTC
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
// held by an officer who is no longer active or is unavailable for that
// service, start open (OFF-6, OFF-2, GEN-2).
// Every assignment starts unconfirmed.
//
// It is all or nothing, and refuses a date that already has morning
// services (ErrServiceExists).
func GenerateMorning(ctx context.Context, d *sql.DB, date time.Time, times []string) ([]Service, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ss, err := GenerateMorningTx(ctx, tx, date, times, "")
	if err != nil {
		return nil, err
	}
	return ss, tx.Commit()
}

// GenerateMorningTx is GenerateMorning inside the caller's transaction,
// recording the calendar occasion the services are for ("" for none).
// A cancelled service on the date doesn't count.
func GenerateMorningTx(ctx context.Context, tx *sql.Tx, date time.Time, times []string, occasion string) ([]Service, error) {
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
	var occ any
	if occasion != "" {
		occ = occasion
	}

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM services WHERE date = ? AND format = 'morning' AND status <> 'cancelled'`,
		day).Scan(&exists); err != nil {
		return nil, err
	}
	if exists > 0 {
		return nil, fmt.Errorf("%w: morning %s", ErrServiceExists, day)
	}

	var out []Service
	for i, start := range times {
		no := i + 1
		res, err := tx.ExecContext(ctx, `
			INSERT INTO services (date, start_time, format, service_no, deacon_team, occasion)
			VALUES (?, ?, 'morning', ?, ?, ?)`, day, start, no, team, occ)
		if err != nil {
			return nil, err
		}
		sid, _ := res.LastInsertId()
		s, err := GetService(ctx, tx, sid)
		if err != nil {
			return nil, err
		}
		if err := fill(ctx, tx, s, ActorSystem); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Slot is which of a day's services this is, for standing unavailability
// (OFF-7): Maundy Thursday counts as evening.
func (s Service) Slot() unavail.Slot { return unavail.SlotOf(s.Format, s.ServiceNo, s.Occasion) }

// fill adds one assignment per position to a new or emptied service,
// from the base roster for its team and service list (GEN-1, OFF-6). A
// man unavailable for the service is left out, so his position starts
// open; the base roster is unchanged (GEN-2).
func fill(ctx context.Context, tx *sql.Tx, s Service, actor string) error {
	entries, err := roster.List(ctx, tx, s.DeaconTeam, s.ServiceNo)
	if err != nil {
		return err
	}
	away, err := unavail.Who(ctx, tx, s.Date, s.Slot())
	if err != nil {
		return err
	}
	for _, e := range entries {
		state, who := Assigned, any(e.OfficerID)
		if e.OfficerID == 0 || away[e.OfficerID] {
			state, who = Open, nil
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
			VALUES (?, ?, ?, ?, ?)`, s.ID, e.Position.ID, who, state, actor)
		if err != nil {
			return fmt.Errorf("service %d %s: %w", s.ServiceNo, e.Position.Code, err)
		}
		aid, _ := res.LastInsertId()
		var holder int64
		if state == Assigned {
			holder = e.OfficerID
		}
		if err := recordEvent(ctx, tx, aid, "", state, holder, actor); err != nil {
			return err
		}
	}
	return nil
}

// CancelAssignments marks every position in a cancelled service
// Cancelled, keeping who held it, with a record of the change (CRC-1).
func CancelAssignments(ctx context.Context, tx *sql.Tx, serviceID int64, actor string) error {
	as, err := Assignments(ctx, tx, serviceID)
	if err != nil {
		return err
	}
	for _, a := range as {
		if a.State == Cancelled {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE assignments SET state = 'cancelled',
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), updated_by = ? WHERE id = ?`, actor, a.ID); err != nil {
			return err
		}
		if err := recordEvent(ctx, tx, a.ID, a.State, Cancelled, a.OfficerID, actor); err != nil {
			return err
		}
	}
	return nil
}

// ErrNotDraft is returned when rebuilding a lineup that isn't a draft.
var ErrNotDraft = errors.New("lineup: not a draft")

// RebuildDraft builds a draft morning lineup again from the base roster
// as it now stands (GEN-1). Nobody has been told of a draft, so nothing
// is sent. The service itself, and its day-of lead, stay. actor is
// recorded on each position (CRC-1).
func RebuildDraft(ctx context.Context, tx *sql.Tx, serviceID int64, actor string) error {
	s, err := GetService(ctx, tx, serviceID)
	if err != nil {
		return err
	}
	if s.Status != Draft || s.Format != "morning" {
		return fmt.Errorf("%w: service %d is %s %s", ErrNotDraft, s.ID, s.Format, s.Status)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM assignments WHERE service_id = ?`, s.ID); err != nil {
		return err
	}
	return fill(ctx, tx, s, actor)
}

// RestoreDraft puts an officer back in a draft lineup where the base
// roster has him and his position is still open, such as when his
// unavailability is removed (GEN-2). It doesn't if he is inactive or
// still unavailable for the service, or already serves in it. It
// returns the position codes he was put back in.
func RestoreDraft(ctx context.Context, tx *sql.Tx, serviceID, officerID int64, actor string) ([]string, error) {
	s, err := GetService(ctx, tx, serviceID)
	if err != nil {
		return nil, err
	}
	if s.Status != Draft || s.Format != "morning" {
		return nil, nil
	}
	if away, err := unavail.Unavailable(ctx, tx, officerID, s.Date, s.Slot()); err != nil || away {
		return nil, err
	}
	var serving int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = ? AND officer_id = ?`,
		s.ID, officerID).Scan(&serving); err != nil || serving > 0 {
		return nil, err
	}
	entries, err := roster.List(ctx, tx, s.DeaconTeam, s.ServiceNo) // active officers only
	if err != nil {
		return nil, err
	}
	var put []string
	for _, e := range entries {
		if e.OfficerID != officerID {
			continue
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE assignments SET state = 'assigned', officer_id = ?, updated_by = ?,
			    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE service_id = ? AND position_id = ? AND state = 'open' AND officer_id IS NULL`,
			officerID, actor, s.ID, e.Position.ID)
		if err != nil {
			return put, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		var aid int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM assignments WHERE service_id = ? AND position_id = ?`,
			s.ID, e.Position.ID).Scan(&aid); err != nil {
			return put, err
		}
		if err := recordEvent(ctx, tx, aid, Open, Assigned, officerID, actor); err != nil {
			return put, err
		}
		put = append(put, e.Position.Code)
	}
	return put, nil
}

// Drafts returns the morning draft services from a date on, by date.
func Drafts(ctx context.Context, q roster.Querier, fromDay string) ([]Service, error) {
	return listServices(ctx, q, serviceCols+` WHERE status = 'draft' AND format = 'morning' AND date >= ?
		ORDER BY date, service_no`, fromDay)
}

// ForOccasion returns the services generated for a calendar occasion
// that aren't cancelled, in service order.
func ForOccasion(ctx context.Context, q roster.Querier, occasion string) ([]Service, error) {
	return listServices(ctx, q, serviceCols+` WHERE occasion = ? AND status <> 'cancelled'
		ORDER BY service_no`, occasion)
}

func listServices(ctx context.Context, q roster.Querier, query string, args ...any) ([]Service, error) {
	rows, err := q.QueryContext(ctx, query, args...)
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
	coalesce(frozen_at, ''), coalesce(occasion, ''), created_at FROM services`

func scanService(s interface{ Scan(...any) error }) (Service, error) {
	var v Service
	err := s.Scan(&v.ID, &v.Date, &v.StartTime, &v.Format, &v.ServiceNo, &v.DeaconTeam, &v.Status, &v.FrozenAt,
		&v.Occasion, &v.CreatedAt)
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
	SELECT a.id, a.service_id, p.id, p.format, p.code, p.side, coalesce(p.number, 0), coalesce(p.spot, ''), p.bread, p.wine,
	       coalesce(a.officer_id, 0), coalesce(o.name, ''), a.state, a.updated_at, a.updated_by
	FROM assignments a
	JOIN positions p ON p.id = a.position_id
	LEFT JOIN officers o ON o.id = a.officer_id`

func scanAssignment(s interface{ Scan(...any) error }) (Assignment, error) {
	var a Assignment
	p := &a.Position
	err := s.Scan(&a.ID, &a.ServiceID, &p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Spot, &p.Bread, &p.Wine,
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

// Held is a position an officer holds in a service.
type Held struct {
	Service    Service
	Assignment Assignment
}

// HeldBy returns the positions an officer holds, assigned or confirmed,
// in published services that haven't started by now, soonest first
// (CRC-11). Drafts are left out: he hasn't been told of them.
func HeldBy(ctx context.Context, q roster.Querier, officerID int64, now time.Time) ([]Held, error) {
	rows, err := q.QueryContext(ctx, assignmentCols+`
		JOIN services s ON s.id = a.service_id
		WHERE a.officer_id = ? AND a.state IN ('assigned', 'confirmed')
		  AND s.status = 'published' AND s.date >= ?
		ORDER BY s.date, coalesce(s.start_time, ''), p.sort`, officerID, now.In(Zone).Format(DateLayout))
	if err != nil {
		return nil, err
	}
	var as []Assignment
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		as = append(as, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Held
	for _, a := range as {
		s, err := GetService(ctx, q, a.ServiceID)
		if err != nil {
			return nil, err
		}
		if starts, err := s.StartsAt(); err == nil && !starts.After(now) {
			continue
		}
		out = append(out, Held{s, a})
	}
	return out, nil
}
