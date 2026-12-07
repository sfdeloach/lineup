package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/settings"
)

// The settings screen (CAL-8, NFR-9, NFR-10): every setting in one form,
// saved together and checked as a whole, and the pause switch.

// settingsFields are the form's fields in page order. The two morning
// times are one setting (morning_times) shown as two fields.
var settingsFields = []string{
	settings.PublishDays, settings.PublishAt, settings.ReminderDays, settings.ReminderAt,
	settings.DeadlineDays, settings.DeadlineAt,
	"morning_1", "morning_2", settings.EveningAt, settings.MaundyAt, settings.GenerateDays,
	settings.DigestAt, settings.AuditMonths, settings.RecordsDays,
}

type settingsData struct {
	Page
	Paused bool
	Held   int // messages held in the outbox
}

func (s *Server) settingsShow(w http.ResponseWriter, r *http.Request) {
	es, err := settings.List(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := newForm(settingsFields...)
	for _, e := range es {
		if e.Key == settings.MorningTimes {
			f.Values["morning_1"], f.Values["morning_2"], _ = strings.Cut(e.Value, ",")
			continue
		}
		f.Values[e.Key] = e.Value
	}
	s.settingsPage(w, r, http.StatusOK, f)
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, status int, f *Form) {
	set, err := settings.Load(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	counts := map[string]int{}
	if err := outboxCounts(r, s.DB, counts); err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &settingsData{Page: s.page(r, "Settings", "settings"), Paused: set.Paused, Held: counts["queued"]}
	d.Form = f
	s.renderAdmin(w, r, status, "settings", d)
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, settingsFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	values := map[string]string{settings.MorningTimes: f.Get("morning_1") + "," + f.Get("morning_2")}
	for _, k := range settingsFields {
		if !strings.HasPrefix(k, "morning_") {
			values[k] = f.Get(k)
		}
	}
	changed, err := admin.SaveSettings(r.Context(), s.DB, actor(r), values)
	var p *settings.Problem
	switch {
	case errors.As(err, &p):
		field := p.Key
		if field == settings.MorningTimes {
			field = "morning_1"
		}
		f.Problems.Add(field, p.Msg)
		s.settingsPage(w, r, http.StatusUnprocessableEntity, f)
	case err != nil:
		s.serverError(w, r, err)
	case len(changed) == 0:
		redirect(w, r, "/admin/settings", "settings-unchanged")
	default:
		redirect(w, r, "/admin/settings", "settings-saved")
	}
}

// settingsPause turns the pause switch on or off (NFR-9). back says
// where to go after: the Lineups page's banner sends "lineups".
func (s *Server) settingsPause(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := parseForm(w, r, "back")
		if err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if err := admin.SetPaused(r.Context(), s.DB, actor(r), paused); err != nil {
			s.serverError(w, r, err)
			return
		}
		key := "resumed"
		if paused {
			key = "paused"
		}
		back := "/admin/settings"
		if f.Get("back") == "lineups" {
			back = "/admin"
		}
		redirect(w, r, back, key)
	}
}
