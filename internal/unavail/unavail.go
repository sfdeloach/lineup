// Package unavail keeps standing unavailability (OFF-7): an RE or deacon
// who can't serve some services over a range of dates. Generation leaves
// his positions open (GEN-2), and while an entry covers a service he
// isn't offered its positions, invited to stand by, or able to claim or
// stand by in it. An entry is deleted the day after it ends.
//
// The package depends on no other Lineup package that reads services, so
// lineup, standby and offer can all ask it who is unavailable.
package unavail

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Slot is which of a day's services an entry can cover.
type Slot string

const (
	First   Slot = "first"   // the 1st morning service
	Second  Slot = "second"  // the 2nd morning service
	Evening Slot = "evening" // an evening service, including Maundy Thursday
)

// SlotOf is the slot of a service, from its format, service number and
// calendar occasion key. Maundy Thursday is run in the morning format
// but held in the evening, so it counts as evening.
func SlotOf(format string, serviceNo int, occasion string) Slot {
	switch {
	case format == "evening" || strings.HasSuffix(occasion, "-maundy"):
		return Evening
	case serviceNo == 2:
		return Second
	default:
		return First
	}
}

// column is the table column for a slot.
func (s Slot) column() string {
	switch s {
	case First:
		return "first"
	case Second:
		return "second"
	case Evening:
		return "evening"
	}
	return ""
}

// DateLayout is how dates are written and stored.
const DateLayout = "2006-01-02"

// MaxDays is the longest an entry may run, to catch a mistyped year.
const MaxDays = 366

var (
	// ErrNotFound is returned when no entry matches.
	ErrNotFound = errors.New("unavail: not found")
	// ErrUnavailable is returned when a man tries to claim a position or
	// stand by in a service he is marked unavailable for.
	ErrUnavailable = errors.New("unavail: marked unavailable for this service")
)

// Entry is one stretch of unavailability.
type Entry struct {
	ID        int64
	OfficerID int64
	Name      string // the officer's name, when read back
	From, To  string // YYYY-MM-DD, inclusive
	First     bool
	Second    bool
	Evening   bool
	CreatedAt string // UTC
	CreatedBy string
}

// Covers reports whether the entry covers a service on date in slot.
func (e Entry) Covers(date string, slot Slot) bool {
	if date < e.From || date > e.To {
		return false
	}
	switch slot {
	case First:
		return e.First
	case Second:
		return e.Second
	case Evening:
		return e.Evening
	}
	return false
}

// Services names the services covered, such as "1st and 2nd service".
func (e Entry) Services() string {
	switch {
	case e.First && e.Second && e.Evening:
		return "all services"
	case e.First && e.Second:
		return "1st and 2nd service"
	case e.First && e.Evening:
		return "1st service and evening"
	case e.Second && e.Evening:
		return "2nd service and evening"
	case e.First:
		return "1st service"
	case e.Second:
		return "2nd service"
	case e.Evening:
		return "evening"
	}
	return "no services"
}

// Dates names the range, such as "Sun Jan 3, 2027 to Sun Mar 28, 2027",
// or the one date.
func (e Entry) Dates() string {
	f := func(s string) string {
		t, err := time.Parse(DateLayout, s)
		if err != nil {
			return s
		}
		return t.Format("Mon Jan 2, 2006")
	}
	if e.From == e.To {
		return f(e.From)
	}
	return f(e.From) + " to " + f(e.To)
}

// Summary is the entry in words for the audit log and the screens,
// such as "2027-01-03 to 2027-03-28, 1st service".
func (e Entry) Summary() string {
	d := e.From
	if e.To != e.From {
		d += " to " + e.To
	}
	return d + ", " + e.Services()
}

// Check returns what's wrong with an entry, by form field (officer,
// from, to, services). today is the local date, YYYY-MM-DD.
func Check(ctx context.Context, q Querier, e Entry, today string) (check.Problems, error) {
	p := check.Problems{}
	if e.OfficerID == 0 {
		p.Add("officer", "Choose the officer.")
	} else {
		var office string
		var active bool
		err := q.QueryRowContext(ctx, `SELECT office, active FROM officers WHERE id = ?`, e.OfficerID).
			Scan(&office, &active)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			p.Add("officer", "Choose the officer.")
		case err != nil:
			return nil, err
		case !active:
			p.Add("officer", "He is inactive, so he isn't scheduled anyway.")
		case office != "RE" && office != "DEACON":
			p.Add("officer", "Only REs and deacons can be marked unavailable. Enter a pastor's evening availability on the service.")
		}
	}
	from, ferr := time.Parse(DateLayout, e.From)
	if ferr != nil || len(e.From) != len(DateLayout) {
		p.Add("from", "Enter the first date he is unavailable, such as 2027-01-03.")
	}
	to, terr := time.Parse(DateLayout, e.To)
	switch {
	case terr != nil || len(e.To) != len(DateLayout):
		p.Add("to", "Enter the last date he is unavailable, such as 2027-03-28. For one service, enter the same date as From.")
	case ferr == nil && to.Before(from):
		p.Add("to", "The last date must be on or after the first date.")
	case e.To < today:
		p.Add("to", "The last date has passed. Enter today or a later date.")
	case ferr == nil && to.Sub(from) > MaxDays*24*time.Hour:
		p.Add("to", "An entry can run for a year at most. Check the year, or enter a second entry.")
	}
	if !e.First && !e.Second && !e.Evening {
		p.Add("services", "Choose at least one service.")
	}
	return p, nil
}

const stamp = "2006-01-02T15:04:05Z"

// Add checks and stores an entry. A refused entry comes back as a
// *check.Error. by is who entered it; today is the local date.
func Add(ctx context.Context, q Querier, e Entry, by, today string, now time.Time) (Entry, error) {
	p, err := Check(ctx, q, e, today)
	if err != nil {
		return e, err
	}
	if err := p.Err(); err != nil {
		return e, err
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO unavailability (officer_id, from_date, to_date, first, second, evening, created_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.OfficerID, e.From, e.To, e.First, e.Second, e.Evening, now.UTC().Format(stamp), by)
	if err != nil {
		return e, err
	}
	id, _ := res.LastInsertId()
	return Get(ctx, q, id)
}

const cols = `SELECT u.id, u.officer_id, o.name, u.from_date, u.to_date, u.first, u.second, u.evening,
	u.created_at, u.created_by FROM unavailability u JOIN officers o ON o.id = u.officer_id`

func scan(s interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	err := s.Scan(&e.ID, &e.OfficerID, &e.Name, &e.From, &e.To, &e.First, &e.Second, &e.Evening,
		&e.CreatedAt, &e.CreatedBy)
	return e, err
}

// Get returns one entry.
func Get(ctx context.Context, q Querier, id int64) (Entry, error) {
	e, err := scan(q.QueryRowContext(ctx, cols+` WHERE u.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}

// Remove deletes an entry.
func Remove(ctx context.Context, q Querier, id int64) error {
	res, err := q.ExecContext(ctx, `DELETE FROM unavailability WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// List returns the entries not yet ended on today (YYYY-MM-DD), by first
// date and name; only one officer's when officerID isn't 0.
func List(ctx context.Context, q Querier, officerID int64, today string) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, cols+` WHERE u.to_date >= ?1 AND (?2 = 0 OR u.officer_id = ?2)
		ORDER BY u.from_date, o.name, u.id`, today, officerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Who returns the officers unavailable for a service on date (YYYY-MM-DD)
// in slot. Evening generation skips them (EVE-3); morning generation
// leaves their positions open (GEN-2).
func Who(ctx context.Context, q Querier, date string, slot Slot) (map[int64]bool, error) {
	col := slot.column()
	if col == "" {
		return nil, errors.New("unavail: unknown slot " + string(slot))
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT officer_id FROM unavailability
		WHERE from_date <= ?1 AND to_date >= ?1 AND `+col+` = 1`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Unavailable reports whether one officer is unavailable for a service
// on date in slot.
func Unavailable(ctx context.Context, q Querier, officerID int64, date string, slot Slot) (bool, error) {
	who, err := Who(ctx, q, date, slot)
	return who[officerID], err
}

// Prune deletes the entries that ended before today (YYYY-MM-DD): they
// expire on their own (OFF-7). It returns how many.
func Prune(ctx context.Context, q Querier, today string) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM unavailability WHERE to_date < ?`, today)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
