package settings_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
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
	if !reflect.DeepEqual(s, settings.Default()) {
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
	if len(es) != 14 {
		t.Errorf("List has %d entries, want 14", len(es))
	}
	for _, e := range es {
		if !e.Default {
			t.Errorf("%s not marked default", e.Key)
		}
	}
}

// CAL-1, GEN-1: the calendar's default times and how far ahead drafts
// are generated are settings, checked like the rest.
func TestCalendarSettings(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	s, err := settings.Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	want := calendar.Defaults{Morning: []string{"09:30", "11:00"}, Evening: "18:00", Maundy: "19:00"}
	if !reflect.DeepEqual(s.Calendar, want) || s.GenerateDays != 14 {
		t.Errorf("calendar defaults = %+v, generate %d", s.Calendar, s.GenerateDays)
	}
	for _, kv := range [][2]string{
		{settings.MorningTimes, "09:30"}, {settings.MorningTimes, "11:00,09:30"}, {settings.MorningTimes, "9:30,11:00"},
		{settings.EveningAt, "6 pm"}, {settings.GenerateDays, "9"}, // before publish_days (10)
	} {
		if err := settings.Set(ctx, d, kv[0], kv[1], "cli"); !errors.Is(err, settings.ErrInvalid) {
			t.Errorf("Set %s = %q: %v, want ErrInvalid", kv[0], kv[1], err)
		}
	}
	if err := settings.Set(ctx, d, settings.MorningTimes, "09:00,10:45", "cli"); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, d, settings.MaundyAt, "19:30", "cli"); err != nil {
		t.Fatal(err)
	}
	s, _ = settings.Load(ctx, d)
	if s.Calendar.Morning[1] != "10:45" || s.Calendar.Maundy != "19:30" {
		t.Errorf("after set: %+v", s.Calendar)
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
		{settings.AuditMonths, "0"},
		{settings.AuditMonths, "121"},
		{settings.RecordsDays, "0"},
		{settings.RecordsDays, "31"}, // REC-2, REC-3: never more than 30
	}
	for _, b := range bad {
		err := settings.Set(ctx, d, b.key, b.value, "staff:1")
		if !errors.Is(err, settings.ErrInvalid) && !errors.Is(err, settings.ErrUnknownKey) {
			t.Errorf("Set(%s, %q): err = %v", b.key, b.value, err)
		}
	}
	if s2, _ := settings.Load(ctx, d); !reflect.DeepEqual(s2, s) {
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

// ACC-8: every settings change is in the audit log, with the actor and
// the old and new value; refused or unchanged values add nothing.
func TestSetAudited(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	if s := settings.Default(); s.RecordsDays != 30 {
		t.Errorf("default records_days = %d, want 30", s.RecordsDays)
	}
	if s := settings.Default(); s.AuditMonths != 12 {
		t.Errorf("default audit_months = %d, want 12", s.AuditMonths)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(settings.Set(ctx, d, settings.AuditMonths, "18", "cli"))
	must(settings.SetPaused(ctx, d, true, "cli"))
	must(settings.SetPaused(ctx, d, true, "cli")) // already paused: not logged
	settings.Set(ctx, d, settings.PublishDays, "ten", "cli")
	es, err := audit.List(ctx, d, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 {
		t.Fatalf("audit has %d entries, want 2: %+v", len(es), es)
	}
	if e := es[0]; e.Kind != audit.Setting || e.Subject != settings.Paused || e.Actor != "cli" ||
		e.Detail != "messages_paused: false → true" {
		t.Errorf("newest entry %+v", e)
	}
	if e := es[1]; e.Subject != settings.AuditMonths || e.Detail != "audit_months: 12 → 18" {
		t.Errorf("older entry %+v", e)
	}
}

// CAL-8, ACC-8: several settings change together or not at all; a
// refusal names the setting it belongs to; each change is audited.
func TestSetMany(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	_, err := settings.SetMany(ctx, d, map[string]string{
		settings.PublishDays: "12", settings.GenerateDays: "11"}, "admin-ui")
	var p *settings.Problem
	if !errors.As(err, &p) || p.Key != settings.GenerateDays || !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("err = %v, want a generate_days problem", err)
	}
	if s, _ := settings.Load(ctx, d); s.PublishDays != 10 {
		t.Error("a refused change was partly stored")
	}
	_, err = settings.SetMany(ctx, d, map[string]string{settings.DigestAt: "7am"}, "admin-ui")
	if !errors.As(err, &p) || p.Key != settings.DigestAt {
		t.Errorf("bad time: %v", err)
	}
	changed, err := settings.SetMany(ctx, d, map[string]string{
		settings.PublishDays: "12", settings.GenerateDays: "16", settings.DeadlineAt: "17:00", settings.DigestAt: "06:30"}, "admin-ui")
	if err != nil || strings.Join(changed, ",") != "alert_digest_at,generate_days,publish_days" {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	s, _ := settings.Load(ctx, d)
	if s.PublishDays != 12 || s.GenerateDays != 16 || s.DigestAt != (settings.Clock{Hour: 6, Minute: 30}) {
		t.Errorf("settings = %+v", s)
	}
	es, _ := audit.List(ctx, d, 10)
	if len(es) != 3 {
		t.Errorf("%d audit entries, want 3", len(es))
	}
}
