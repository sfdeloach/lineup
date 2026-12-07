package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/settings"
)

func settingsForm(over map[string]string) url.Values {
	v := url.Values{
		"publish_days": {"10"}, "publish_at": {"09:00"}, "reminder_days": {"4"}, "reminder_at": {"09:00"},
		"deadline_days": {"2"}, "deadline_at": {"17:00"}, "morning_1": {"09:30"}, "morning_2": {"11:00"},
		"evening_at": {"18:00"}, "maundy_at": {"19:00"}, "generate_days": {"14"}, "alert_digest_at": {"07:00"},
		"audit_months": {"12"},
		"records_days": {"30"},
	}
	for k, x := range over {
		v.Set(k, x)
	}
	return v
}

// CAL-8, ACC-8, NFR-2: the settings screen shows every setting; a
// refused value comes back by its field with nothing saved; a good one
// saves and is audited.
func TestSettingsScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	code, body := f.get(t, "/admin/settings")
	if code != http.StatusOK {
		t.Fatalf("GET: %d", code)
	}
	contains(t, body, `value="09:30"`, `value="11:00"`, `name="alert_digest_at"`, "Services already generated keep their times",
		"Pause all outgoing messages")

	code, _, body = f.post(t, "/admin/settings", settingsForm(map[string]string{"publish_days": "12", "morning_2": "09:00"}))
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "The 2nd morning service must start after the 1st.") ||
		!strings.Contains(body, `href="#f-morning_1"`) {
		t.Errorf("refused: %d", code)
	}
	if s, _ := settings.Load(ctx, f.d); s.PublishDays != 10 {
		t.Error("a refused form was partly saved")
	}
	code, h, _ := f.post(t, "/admin/settings", settingsForm(nil))
	wantRedirect(t, code, h, "/admin/settings?done=settings-unchanged")
	code, h, _ = f.post(t, "/admin/settings", settingsForm(map[string]string{"morning_2": "11:15", "alert_digest_at": "06:30"}))
	wantRedirect(t, code, h, "/admin/settings?done=settings-saved")
	s, _ := settings.Load(ctx, f.d)
	if s.Calendar.Morning[1] != "11:15" || s.DigestAt.String() != "06:30" {
		t.Errorf("settings = %+v", s)
	}
	if es, _ := audit.List(ctx, f.d, 5); len(es) != 2 || es[0].Actor != f.adminRef(t) {
		t.Errorf("audit = %+v", es)
	}
}

// NFR-9: pause and resume from the screens, each audited.
func TestPauseResumeScreens(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	code, h, _ := f.post(t, "/admin/settings/pause", url.Values{})
	wantRedirect(t, code, h, "/admin/settings?done=paused")
	if s, _ := settings.Load(ctx, f.d); !s.Paused {
		t.Fatal("not paused")
	}
	_, body := f.get(t, "/admin")
	contains(t, body, "Messages are paused", `action="/admin/settings/resume"`)
	code, h, _ = f.post(t, "/admin/settings/resume", url.Values{"back": {"lineups"}})
	wantRedirect(t, code, h, "/admin?done=resumed")
	if s, _ := settings.Load(ctx, f.d); s.Paused {
		t.Error("still paused")
	}
	if es, _ := audit.List(ctx, f.d, 5); len(es) != 2 {
		t.Errorf("audit = %+v", es)
	}
}

// NFR-10: alerts are marked seen one at a time or all of a kind.
func TestAlertsScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	alert.Raise(ctx, f.d, "a", alert.SendFailed, "Two emails could not be sent.", now)
	alert.Raise(ctx, f.d, "b", alert.SendFailed, "One more email could not be sent.", now)
	alert.Raise(ctx, f.d, "c", alert.JobLate, "The publish ran late.", now)
	_, body := f.get(t, "/admin/alerts")
	contains(t, body, "Messages not sent (2)", "Mark all 2 seen", "Scheduled jobs that ran late (1)")
	if strings.Count(body, "Mark all") != 1 {
		t.Error("Mark all shown for a kind with one alert")
	}
	as, _ := alert.Open(ctx, f.d)
	code, h, _ := f.post(t, "/admin/alerts/"+itoa(as[2].ID)+"/ack", url.Values{})
	wantRedirect(t, code, h, "/admin/alerts?done=alert-seen")
	code, _, _ = f.post(t, "/admin/alerts/"+itoa(as[2].ID)+"/ack", url.Values{})
	if code != http.StatusConflict {
		t.Errorf("twice: %d", code)
	}
	code, h, _ = f.post(t, "/admin/alerts/ack-kind", url.Values{"kind": {alert.SendFailed}})
	wantRedirect(t, code, h, "/admin/alerts?done=alerts-seen")
	_, body = f.get(t, "/admin/alerts")
	contains(t, body, "No open alerts.", "Seen recently", "Two emails could not be sent.")
}
