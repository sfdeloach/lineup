package calendar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/lineup"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ErrNotFound is returned for a key that names no occasion.
var ErrNotFound = errors.New("calendar: no such occasion")

const stamp = "2006-01-02T15:04:05Z"

// Ligonier returns the Ligonier Sunday entered for a year, or "".
func Ligonier(ctx context.Context, q Querier, year int) (string, error) {
	var d string
	err := q.QueryRowContext(ctx, `SELECT date FROM ligonier_sundays WHERE year = ?`, year).Scan(&d)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return d, err
}

// CheckLigonier says what's wrong with a Ligonier Sunday for a year.
// An empty date clears it.
func CheckLigonier(year int, date string) check.Problems {
	p := check.Problems{}
	if date == "" {
		return p
	}
	t, err := lineup.ParseDate(date)
	switch {
	case err != nil:
		p.Add("date", "Enter the date as YYYY-MM-DD, such as 2027-03-07.")
	case t.Year() != year:
		p.Add("date", fmt.Sprintf("Enter a date in %d.", year))
	case t.Weekday() != time.Sunday:
		p.Add("date", fmt.Sprintf("%s is a %s. Enter a Sunday.", date, t.Weekday()))
	}
	return p
}

// SetLigonier records a year's Ligonier Sunday (CAL-4); an empty date
// clears it. It returns the date it replaced.
func SetLigonier(ctx context.Context, q Querier, year int, date, by string, now time.Time) (string, error) {
	if err := CheckLigonier(year, date).Err(); err != nil {
		return "", err
	}
	old, err := Ligonier(ctx, q, year)
	if err != nil {
		return "", err
	}
	if date == "" {
		_, err = q.ExecContext(ctx, `DELETE FROM ligonier_sundays WHERE year = ?`, year)
		return old, err
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO ligonier_sundays (year, date, updated_at, updated_by) VALUES (?, ?, ?, ?)
		ON CONFLICT (year) DO UPDATE SET date = excluded.date,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		year, date, now.UTC().Format(stamp), by)
	return old, err
}

// Change is a change to one rule occasion (Occurrence set) or an added
// occasion (Occurrence "").
type Change struct {
	ID         int64
	Occurrence string
	Cancelled  bool
	Date       string
	Format     string
	Times      []string
}

func scanChange(s interface{ Scan(...any) error }) (Change, error) {
	var c Change
	var occ, date, format, times sql.NullString
	if err := s.Scan(&c.ID, &occ, &c.Cancelled, &date, &format, &times); err != nil {
		return c, err
	}
	c.Occurrence, c.Date, c.Format = occ.String, date.String, format.String
	if times.String != "" {
		c.Times = strings.Split(times.String, ",")
	}
	return c, nil
}

const changeCols = `SELECT id, occurrence, cancelled, date, format, times FROM calendar_changes`

// Changes returns every stored change and addition.
func Changes(ctx context.Context, q Querier) ([]Change, error) {
	rows, err := q.QueryContext(ctx, changeCols+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cs []Change
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, err
		}
		cs = append(cs, c)
	}
	return cs, rows.Err()
}

// Save stores a change to a rule occasion, replacing any earlier one,
// or adds (ID 0) or updates an added occasion. It returns the row's ID.
// Call Check first; the database refuses only what is malformed.
func Save(ctx context.Context, q Querier, c Change, by string, now time.Time) (int64, error) {
	var occ, date, format, times any
	if c.Occurrence != "" {
		occ = c.Occurrence
	}
	if !c.Cancelled {
		date, format, times = c.Date, c.Format, strings.Join(c.Times, ",")
	}
	at := now.UTC().Format(stamp)
	switch {
	case c.Occurrence != "":
		var id int64
		err := q.QueryRowContext(ctx, `
			INSERT INTO calendar_changes (occurrence, cancelled, date, format, times, updated_at, updated_by)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (occurrence) DO UPDATE SET cancelled = excluded.cancelled, date = excluded.date,
				format = excluded.format, times = excluded.times,
				updated_at = excluded.updated_at, updated_by = excluded.updated_by
			RETURNING id`, occ, c.Cancelled, date, format, times, at, by).Scan(&id)
		return id, err
	case c.ID == 0:
		res, err := q.ExecContext(ctx, `
			INSERT INTO calendar_changes (cancelled, date, format, times, updated_at, updated_by)
			VALUES (0, ?, ?, ?, ?, ?)`, date, format, times, at, by)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	default:
		res, err := q.ExecContext(ctx, `
			UPDATE calendar_changes SET date = ?, format = ?, times = ?, updated_at = ?, updated_by = ?
			WHERE id = ? AND occurrence IS NULL`, date, format, times, at, by, c.ID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return 0, ErrNotFound
		}
		return c.ID, nil
	}
}

// Reset puts a rule occasion back to the rule.
func Reset(ctx context.Context, q Querier, occurrence string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM calendar_changes WHERE occurrence = ?`, occurrence)
	return err
}

// Remove deletes an added occasion.
func Remove(ctx context.Context, q Querier, id int64) error {
	res, err := q.ExecContext(ctx, `DELETE FROM calendar_changes WHERE id = ? AND occurrence IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// Effective returns the occasions dated from..to (YYYY-MM-DD, both
// included) as they now stand: the rule with each year's Ligonier
// Sunday, then the stored changes and additions (CAL-3). A cancelled
// rule occasion is listed on its rule date, marked Cancelled, so the
// 12-month view can show it (CAL-9).
func Effective(ctx context.Context, q Querier, d Defaults, from, to string) ([]Occasion, error) {
	all, err := occasions(ctx, q, d, from, to)
	if err != nil {
		return nil, err
	}
	var out []Occasion
	for _, o := range all {
		if o.Date >= from && o.Date <= to {
			out = append(out, o)
		}
	}
	return out, nil
}

// occasions works out every occasion in the years from..to span, plus
// any year a stored change belongs to, so a move across a year end is
// still found.
func occasions(ctx context.Context, q Querier, d Defaults, from, to string) ([]Occasion, error) {
	cs, err := Changes(ctx, q)
	if err != nil {
		return nil, err
	}
	y0, y1, err := yearSpan(from, to)
	if err != nil {
		return nil, err
	}
	years := map[int]bool{}
	for y := y0 - 1; y <= y1+1; y++ {
		years[y] = true
	}
	for _, c := range cs {
		if y, ok := KeyYear(c.Occurrence); ok {
			years[y] = true
		}
	}
	byKey := map[string]Change{}
	var added []Change
	for _, c := range cs {
		if c.Occurrence == "" {
			added = append(added, c)
		} else {
			byKey[c.Occurrence] = c
		}
	}
	var out []Occasion
	for y := range years {
		lig, err := Ligonier(ctx, q, y)
		if err != nil {
			return nil, err
		}
		for _, o := range Rule(y, lig, d) {
			if c, ok := byKey[o.Key]; ok {
				o.ChangeID = c.ID
				if c.Cancelled {
					o.Source = Cancelled
				} else {
					o.Source, o.Date, o.Format, o.Times = Changed, c.Date, c.Format, c.Times
				}
			}
			out = append(out, o)
		}
	}
	for _, c := range added {
		out = append(out, Occasion{Key: AddedKey(c.ID), Kind: KindAdded, Date: c.Date, Format: c.Format,
			Times: c.Times, Source: Added, ChangeID: c.ID})
	}
	sortOccasions(out)
	return out, nil
}

func yearSpan(from, to string) (int, int, error) {
	f, err := lineup.ParseDate(from)
	if err != nil {
		return 0, 0, err
	}
	t, err := lineup.ParseDate(to)
	if err != nil {
		return 0, 0, err
	}
	return f.Year(), t.Year(), nil
}

// Find returns the occasion a key names, as it now stands.
func Find(ctx context.Context, q Querier, d Defaults, key string) (Occasion, error) {
	var from string
	if y, ok := KeyYear(key); ok {
		from = fmt.Sprintf("%04d-01-01", y)
	} else if id, ok := AddedID(key); ok {
		var date string
		err := q.QueryRowContext(ctx, `SELECT date FROM calendar_changes WHERE id = ? AND occurrence IS NULL`, id).Scan(&date)
		if errors.Is(err, sql.ErrNoRows) {
			return Occasion{}, ErrNotFound
		}
		if err != nil {
			return Occasion{}, err
		}
		from = date
	} else {
		return Occasion{}, ErrNotFound
	}
	all, err := occasions(ctx, q, d, from, from)
	if err != nil {
		return Occasion{}, err
	}
	for _, o := range all {
		if o.Key == key {
			return o, nil
		}
	}
	return Occasion{}, ErrNotFound
}

// Check says what's wrong with a change or addition (CAL-3), field by
// field: date, format, time1 and time2 (the 2nd service, morning format
// only). today is the earliest date a service may be put on. key is the
// occasion being changed ("" when adding), so it doesn't clash with
// itself.
func Check(ctx context.Context, q Querier, d Defaults, key string, c Change, today string) (check.Problems, error) {
	p := check.Problems{}
	if c.Cancelled {
		return p, nil
	}
	t, err := lineup.ParseDate(c.Date)
	switch {
	case c.Date == "":
		p.Add("date", "Enter the date, such as 2027-01-10.")
	case err != nil:
		p.Add("date", "Enter the date as YYYY-MM-DD, such as 2027-01-10.")
	case c.Date < today:
		p.Add("date", "Choose today or a later date.")
	}
	if c.Format != Morning && c.Format != Evening {
		p.Add("format", "Choose morning or evening format.")
	}
	t1, t2 := "", ""
	if len(c.Times) > 0 {
		t1 = c.Times[0]
	}
	if len(c.Times) > 1 {
		t2 = c.Times[1]
	}
	if !validTime(t1) {
		p.Add("time1", "Enter the start time as HH:MM on the 24-hour clock, such as 09:30 or 18:00.")
	}
	switch {
	case len(c.Times) > 2:
		p.Add("time2", "A service day has at most two services.")
	case t2 == "":
	case c.Format == Evening:
		p.Add("time2", "An evening service has one service. Leave the 2nd service time blank.")
	case !validTime(t2):
		p.Add("time2", "Enter the start time as HH:MM on the 24-hour clock, such as 11:00, or leave it blank.")
	case validTime(t1) && t2 <= t1:
		p.Add("time2", "The 2nd service must start after the 1st.")
	}
	if _, bad := p["date"]; bad || err != nil {
		return p, nil
	}
	// Two occasions of the same format can't share a date: a date's
	// services are numbered 1st and 2nd within their format.
	all, err := occasions(ctx, q, d, c.Date, c.Date)
	if err != nil {
		return nil, err
	}
	for _, o := range all {
		if o.Key != key && o.Date == c.Date && o.Format == c.Format && o.Source != Cancelled {
			p.Add("date", fmt.Sprintf("%s already has a %s-format service (%s). Change that one instead.",
				t.Format("Monday, January 2, 2006"), c.Format, o.Name()))
		}
	}
	return p, nil
}

func validTime(s string) bool {
	if len(s) != 5 {
		return false
	}
	_, err := time.Parse(lineup.TimeLayout, s)
	return err == nil
}

// SameAsRule reports whether a change to a rule occasion would leave it
// exactly as the rule has it, so it can be reset instead of stored.
func SameAsRule(d Defaults, o Occasion, c Change) bool {
	return o.Kind != KindAdded && !c.Cancelled && c.Date == o.RuleDate && c.Format == ruleFormat(o.Kind) &&
		slices.Equal(c.Times, d.RuleTimes(o.Kind))
}

func ruleFormat(kind string) string {
	if kind == KindEvening {
		return Evening
	}
	return Morning
}

// RuleTimes is the start times the rule gives an occasion of this kind.
func (d Defaults) RuleTimes(kind string) []string {
	switch kind {
	case KindMorning:
		return append([]string(nil), d.Morning...)
	case KindEvening:
		return []string{d.Evening}
	case KindMaundy:
		return []string{d.Maundy}
	}
	return nil
}
