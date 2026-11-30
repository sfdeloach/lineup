// Package settings holds what the administrator can change without a
// restart: when scheduled sends happen (CAL-8), the switch that pauses
// all outgoing messages (NFR-9), how long the audit log is kept (ACC-8),
// and the calendar's default start times and how far ahead lineups are
// generated (CAL-1). Every change is recorded in the audit log.
//
// Values live in the settings table. A key with no row has the default
// written here, so a fresh database needs no setup and the defaults are
// in one place.
package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/lineup"
)

// Keys.
const (
	PublishDays  = "publish_days"  // days before the service the lineup is published (GEN-4)
	PublishAt    = "publish_at"    // local time of day, HH:MM
	ReminderDays = "reminder_days" // days before: reminder to unconfirmed men (NOT-2)
	ReminderAt   = "reminder_at"
	DeadlineDays = "deadline_days" // days before: freeze and summary (REC-1, NOT-3)
	DeadlineAt   = "deadline_at"
	Paused       = "messages_paused" // "true" holds every outgoing message (NFR-9)
	AuditMonths  = "audit_months"    // months the audit log is kept (ACC-8)
	GenerateDays = "generate_days"   // days before the service its draft lineup is generated (GEN-1)
	MorningTimes = "morning_times"   // the rule's 1st and 2nd morning service times, HH:MM,HH:MM (CAL-1)
	EveningAt    = "evening_at"      // the rule's evening service time
	MaundyAt     = "maundy_at"       // the rule's Maundy Thursday service time
)

// defaults, per SPEC §5: publish 9:00 am on day −10, reminder 9:00 am on
// day −4, deadline 5:00 pm on day −2, Eastern. Messages not paused.
var defaults = map[string]string{
	PublishDays:  "10",
	PublishAt:    "09:00",
	ReminderDays: "4",
	ReminderAt:   "09:00",
	DeadlineDays: "2",
	DeadlineAt:   "17:00",
	Paused:       "false",
	AuditMonths:  "12",
	GenerateDays: "14",
	MorningTimes: "09:30,11:00",
	EveningAt:    "18:00",
	MaundyAt:     "19:00",
}

// Help describes each key, for the CLI.
var Help = map[string]string{
	PublishDays:  "days before the service that the lineup is published",
	PublishAt:    "time of day (HH:MM, Eastern) the lineup is published",
	ReminderDays: "days before the service that unconfirmed men are reminded",
	ReminderAt:   "time of day (HH:MM, Eastern) of the reminder",
	DeadlineDays: "days before the service of the deadline (freeze and summary)",
	DeadlineAt:   "time of day (HH:MM, Eastern) of the deadline",
	Paused:       "true holds every outgoing message in the outbox",
	AuditMonths:  "months the audit log is kept (1 to 120)",
	GenerateDays: "days before the service that its draft lineup is generated from the base roster (at least publish_days)",
	MorningTimes: "start times of the 1st and 2nd morning services by the calendar rule (HH:MM,HH:MM, Eastern)",
	EveningAt:    "start time of the evening service by the calendar rule (HH:MM, Eastern)",
	MaundyAt:     "start time of the Maundy Thursday service by the calendar rule (HH:MM, Eastern)",
}

var (
	// ErrUnknownKey is returned for a key that isn't a setting.
	ErrUnknownKey = errors.New("settings: unknown key")
	// ErrInvalid is returned for a value a setting can't take.
	ErrInvalid = errors.New("settings: invalid value")
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Clock is a local time of day.
type Clock struct{ Hour, Minute int }

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

func parseClock(s string) (Clock, error) {
	t, err := time.Parse(lineup.TimeLayout, s)
	if err != nil || len(s) != 5 {
		return Clock{}, fmt.Errorf("%w: %q: want HH:MM", ErrInvalid, s)
	}
	return Clock{t.Hour(), t.Minute()}, nil
}

// Schedule is when a service's scheduled jobs fall: a number of calendar
// days before the service date, at a local time of day (CAL-8).
type Schedule struct {
	PublishDays, ReminderDays, DeadlineDays int
	PublishAt, ReminderAt, DeadlineAt       Clock
}

// Settings is every setting, typed.
type Settings struct {
	Schedule
	Paused       bool
	AuditMonths  int
	GenerateDays int
	Calendar     calendar.Defaults // the rule's start times
}

// Due is when one service's jobs fall.
type Due struct {
	Publish, Reminder, Deadline time.Time
}

// Due works out a service's job times from its date (YYYY-MM-DD). Each
// counts calendar days back from the date, whatever its weekday, at the
// time of day in Eastern time, so daylight saving changes between the
// job and the service don't move it (CAL-7).
func (s Schedule) Due(date string) (Due, error) {
	d, err := lineup.ParseDate(date)
	if err != nil {
		return Due{}, err
	}
	at := func(days int, c Clock) time.Time {
		return time.Date(d.Year(), d.Month(), d.Day()-days, c.Hour, c.Minute, 0, 0, lineup.Zone)
	}
	return Due{
		Publish:  at(s.PublishDays, s.PublishAt),
		Reminder: at(s.ReminderDays, s.ReminderAt),
		Deadline: at(s.DeadlineDays, s.DeadlineAt),
	}, nil
}

// raw reads every stored value, over the defaults.
func raw(ctx context.Context, q Querier) (map[string]string, error) {
	m := make(map[string]string, len(defaults))
	maps.Copy(m, defaults)
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		if _, ok := defaults[k]; ok {
			m[k] = v
		}
	}
	return m, rows.Err()
}

// parse turns raw values into Settings and checks they make sense
// together: publish before the reminder, the reminder before the
// deadline, and the deadline at least a day before the service.
func parse(m map[string]string) (Settings, error) {
	var s Settings
	var err error
	days := func(key string) int {
		if err != nil {
			return 0
		}
		n, e := strconv.Atoi(m[key])
		if e != nil || n < 0 || n > 60 {
			err = fmt.Errorf("%w: %s = %q: want whole days, 0 to 60", ErrInvalid, key, m[key])
		}
		return n
	}
	clock := func(key string) Clock {
		if err != nil {
			return Clock{}
		}
		c, e := parseClock(m[key])
		if e != nil {
			err = fmt.Errorf("%s: %w", key, e)
		}
		return c
	}
	s.PublishDays, s.PublishAt = days(PublishDays), clock(PublishAt)
	s.ReminderDays, s.ReminderAt = days(ReminderDays), clock(ReminderAt)
	s.DeadlineDays, s.DeadlineAt = days(DeadlineDays), clock(DeadlineAt)
	if err != nil {
		return s, err
	}
	switch m[Paused] {
	case "true":
		s.Paused = true
	case "false":
	default:
		return s, fmt.Errorf("%w: %s = %q: want true or false", ErrInvalid, Paused, m[Paused])
	}
	n, e := strconv.Atoi(m[AuditMonths])
	if e != nil || n < 1 || n > 120 {
		return s, fmt.Errorf("%w: %s = %q: want whole months, 1 to 120", ErrInvalid, AuditMonths, m[AuditMonths])
	}
	s.AuditMonths = n

	s.GenerateDays = days(GenerateDays)
	mt := strings.Split(m[MorningTimes], ",")
	if len(mt) != 2 {
		err = fmt.Errorf("%w: %s = %q: want two times, HH:MM,HH:MM", ErrInvalid, MorningTimes, m[MorningTimes])
	}
	var m1, m2 Clock
	if err == nil {
		m1, m2 = clockOf(MorningTimes, mt[0], &err), clockOf(MorningTimes, mt[1], &err)
	}
	ev, md := clock(EveningAt), clock(MaundyAt)
	if err != nil {
		return s, err
	}
	if m2.String() <= m1.String() {
		return s, fmt.Errorf("%w: %s: the 2nd service must start after the 1st", ErrInvalid, MorningTimes)
	}
	s.Calendar = calendar.Defaults{Morning: []string{m1.String(), m2.String()}, Evening: ev.String(), Maundy: md.String()}
	if s.GenerateDays < s.PublishDays {
		return s, fmt.Errorf("%w: %s (%d) must be at least %s (%d), so a lineup is generated before it is published",
			ErrInvalid, GenerateDays, s.GenerateDays, PublishDays, s.PublishDays)
	}

	// Compare the actual moments, for a sample date, so a same-day
	// publish and reminder are ordered by time of day.
	due, _ := s.Due("2027-01-03")
	if !due.Publish.Before(due.Reminder) || !due.Reminder.Before(due.Deadline) {
		return s, fmt.Errorf("%w: publish must come before the reminder, and the reminder before the deadline", ErrInvalid)
	}
	if s.DeadlineDays < 1 {
		return s, fmt.Errorf("%w: the deadline must be at least 1 day before the service", ErrInvalid)
	}
	return s, nil
}

func clockOf(key, v string, err *error) Clock {
	if *err != nil {
		return Clock{}
	}
	c, e := parseClock(v)
	if e != nil {
		*err = fmt.Errorf("%s: %w", key, e)
	}
	return c
}

// Load reads the current settings.
func Load(ctx context.Context, q Querier) (Settings, error) {
	m, err := raw(ctx, q)
	if err != nil {
		return Settings{}, err
	}
	return parse(m)
}

// Default is the settings with nothing stored.
func Default() Settings {
	s, err := parse(defaults)
	if err != nil {
		panic(err)
	}
	return s
}

// Entry is one setting as stored or defaulted.
type Entry struct {
	Key, Value string
	Default    bool
	UpdatedAt  string
	UpdatedBy  string
}

// List returns every setting in key order, marking those at their default.
func List(ctx context.Context, q Querier) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value, updated_at, updated_by FROM settings`)
	if err != nil {
		return nil, err
	}
	stored := map[string]Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Key, &e.Value, &e.UpdatedAt, &e.UpdatedBy); err != nil {
			rows.Close()
			return nil, err
		}
		stored[e.Key] = e
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var es []Entry
	for k, v := range defaults {
		e, ok := stored[k]
		if !ok {
			e = Entry{Key: k, Value: v, Default: true}
		}
		es = append(es, e)
	}
	sort.Slice(es, func(i, j int) bool { return es[i].Key < es[j].Key })
	return es, nil
}

// Set changes one setting. The new value is checked against the others,
// and nothing is stored if the result doesn't make sense. by is the
// actor making the change, which is recorded in the audit log (ACC-8)
// in the same transaction. Setting a value it already has does nothing.
func Set(ctx context.Context, q Querier, key, value, by string) error {
	if d, ok := q.(*sql.DB); ok {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := set(ctx, tx, key, value, by); err != nil {
			return err
		}
		return tx.Commit()
	}
	return set(ctx, q, key, value, by)
}

func set(ctx context.Context, q Querier, key, value, by string) error {
	if _, ok := defaults[key]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	m, err := raw(ctx, q)
	if err != nil {
		return err
	}
	old := m[key]
	m[key] = value
	if _, err := parse(m); err != nil {
		return err
	}
	if old == value {
		return nil
	}
	if _, err = q.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_by) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_by = excluded.updated_by,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`, key, value, by); err != nil {
		return err
	}
	return audit.Record(ctx, q, audit.Entry{Actor: by, Kind: audit.Setting, Subject: key, Action: "set",
		Detail: audit.Diff(audit.Field{Name: key, Old: old, New: value})})
}

// SetPaused turns the pause switch on or off (NFR-9).
func SetPaused(ctx context.Context, q Querier, paused bool, by string) error {
	return Set(ctx, q, Paused, strconv.FormatBool(paused), by)
}

// Hold reports whether outgoing messages are paused, for outbox.Worker.Hold
// (NFR-9). It reads the switch on every call, so pausing needs no restart.
func Hold(q Querier) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		s, err := Load(ctx, q)
		return s.Paused, err
	}
}
