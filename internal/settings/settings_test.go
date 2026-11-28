package settings_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/settings"
)

// CAL-8: with nothing stored, the defaults are publish 9:00 am on day
// −10, reminder 9:00 am on day −4, deadline 5:00 pm on day −2; not paused.
func TestDefaults(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	s, err := settings.Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if s != settings.Default() {
		t.Errorf("Load = %+v, want defaults %+v", s, settings.Default())
	}
	want := settings.Schedule{
		PublishDays: 10, PublishAt: settings.Clock{Hour: 9},
		ReminderDays: 4, ReminderAt: settings.Clock{Hour: 9},
		DeadlineDays: 2, DeadlineAt: settings.Clock{Hour: 17},
	}
	if s.Schedule != want || s.Paused {
		t.Errorf("defaults = %+v", s)
	}
	es, err := settings.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 7 {
		t.Errorf("List has %d entries, want 7", len(es))
	}
	for _, e := range es {
		if !e.Default {
			t.Errorf("%s not marked default", e.Key)
		}
	}
}

// CAL-8, NFR-9: settings change without a restart and are checked first.
func TestSet(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	if err := settings.Set(ctx, d, settings.PublishDays, "12", "staff:1"); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, d, settings.DeadlineAt, "18:30", "staff:1"); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetPaused(ctx, d, true, "staff:1"); err != nil {
		t.Fatal(err)
	}
	s, err := settings.Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if s.PublishDays != 12 || s.DeadlineAt != (settings.Clock{Hour: 18, Minute: 30}) || !s.Paused {
		t.Errorf("after Set: %+v", s)
	}
	if err := settings.SetPaused(ctx, d, false, "staff:1"); err != nil {
		t.Fatal(err)
	}
	if s, err = settings.Load(ctx, d); err != nil || s.Paused {
		t.Errorf("still paused: %+v, %v", s, err)
	}
	es, _ := settings.List(ctx, d)
	for _, e := range es {
		if e.Key == settings.PublishDays && (e.Default || e.Value != "12" || e.UpdatedBy != "staff:1") {
			t.Errorf("entry %+v", e)
		}
	}

	bad := []struct{ key, value string }{
		{"no_such_key", "1"},
		{settings.PublishDays, "ten"},
		{settings.PublishDays, "-1"},
		{settings.PublishAt, "9:00"},
		{settings.PublishAt, "25:00"},
		{settings.ReminderDays, "13"}, // before publish (12)
		{settings.DeadlineDays, "0"},  // the day of the service
		{settings.DeadlineDays, "5"},  // before the reminder
		{settings.Paused, "yes"},
	}
	for _, b := range bad {
		err := settings.Set(ctx, d, b.key, b.value, "staff:1")
		if !errors.Is(err, settings.ErrInvalid) && !errors.Is(err, settings.ErrUnknownKey) {
			t.Errorf("Set(%s, %q): err = %v", b.key, b.value, err)
		}
	}
	if s2, _ := settings.Load(ctx, d); s2 != s {
		t.Errorf("a refused Set changed settings: %+v", s2)
	}

	// Same day, ordered by time of day: reminder and deadline both day −2.
	if err := settings.Set(ctx, d, settings.ReminderDays, "2", "staff:1"); err != nil {
		t.Errorf("reminder at 9:00 on the deadline day: %v", err)
	}
	if err := settings.Set(ctx, d, settings.ReminderAt, "19:00", "staff:1"); !errors.Is(err, settings.ErrInvalid) {
		t.Errorf("reminder after the deadline: err = %v", err)
	}
}

// CAL-7, CAL-8: job times count calendar days back, any weekday, at the
// Eastern time of day, across daylight saving changes.
func TestDue(t *testing.T) {
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name, date                  string
		publish, reminder, deadline string
	}{
		{"January Sunday", "2027-01-03",
			"2026-12-24T14:00:00Z", "2026-12-30T14:00:00Z", "2027-01-01T22:00:00Z"},
		// Easter 2027 is March 28.
		{"Maundy Thursday", "2027-03-25",
			"2027-03-15T13:00:00Z", "2027-03-21T13:00:00Z", "2027-03-23T21:00:00Z"},
		// DST starts 2027-03-14: publish in EST, the rest in EDT.
		{"spring-forward week", "2027-03-21",
			"2027-03-11T14:00:00Z", "2027-03-17T13:00:00Z", "2027-03-19T21:00:00Z"},
		// The service on the day DST starts: everything before it, in EST.
		{"spring-forward day", "2027-03-14",
			"2027-03-04T14:00:00Z", "2027-03-10T14:00:00Z", "2027-03-12T22:00:00Z"},
		// DST ends 2027-11-07, the morning of the service: jobs in EDT.
		{"fall-back day", "2027-11-07",
			"2027-10-28T13:00:00Z", "2027-11-03T13:00:00Z", "2027-11-05T21:00:00Z"},
		// The week after: publish in EDT, the rest in EST.
		{"fall-back week", "2027-11-14",
			"2027-11-04T13:00:00Z", "2027-11-10T14:00:00Z", "2027-11-12T22:00:00Z"},
	}
	s := settings.Default().Schedule
	for _, c := range cases {
		due, err := s.Due(c.date)
		if err != nil {
			t.Fatal(err)
		}
		if !due.Publish.Equal(utc(c.publish)) || !due.Reminder.Equal(utc(c.reminder)) || !due.Deadline.Equal(utc(c.deadline)) {
			t.Errorf("%s: got %v / %v / %v", c.name, due.Publish.UTC(), due.Reminder.UTC(), due.Deadline.UTC())
		}
	}
	if _, err := s.Due("2027-1-3"); err == nil {
		t.Error("bad date accepted")
	}
}
