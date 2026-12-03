package web

import (
	"errors"
	"net/http"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/alert"
)

// The alerts screen (NFR-10, NOT-9): open alerts by kind, each marked
// seen on its own or with the rest of its kind, and the latest seen.

type alertGroup struct {
	Kind, Name string
	Alerts     []alert.Alert
}

type alertsData struct {
	Page
	Groups []alertGroup
	Recent []alert.Alert
}

// When is when an alert was raised, Eastern.
func (alertsData) When(a alert.Alert) string { return eastern(a.CreatedAt) }

// Seen is when an alert was marked seen, Eastern.
func (alertsData) Seen(a alert.Alert) string { return eastern(a.AckedAt) }

func (s *Server) alertsShow(w http.ResponseWriter, r *http.Request) {
	s.alertsPage(w, r, http.StatusOK, "")
}

func (s *Server) alertsPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	open, err := alert.Open(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &alertsData{Page: s.page(r, "Alerts", "alerts")}
	d.Problem = problem
	at := map[string]int{}
	for _, a := range open {
		i, ok := at[a.Kind]
		if !ok {
			i = len(d.Groups)
			at[a.Kind] = i
			d.Groups = append(d.Groups, alertGroup{Kind: a.Kind, Name: alert.KindName(a.Kind)})
		}
		d.Groups[i].Alerts = append(d.Groups[i].Alerts, a)
	}
	if d.Recent, err = alert.Recent(r.Context(), s.DB, 20); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, status, "alerts", d)
}

func (s *Server) alertAck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "alert")
		return
	}
	if _, err := parseForm(w, r); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	err := admin.AckAlert(r.Context(), s.DB, actor(r), id, s.now())
	switch {
	case errors.Is(err, alert.ErrNotFound):
		s.alertsPage(w, r, http.StatusConflict, "That alert has already been marked seen.")
	case err != nil:
		s.serverError(w, r, err)
	default:
		redirect(w, r, "/admin/alerts", "alert-seen")
	}
}

func (s *Server) alertAckKind(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "kind")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if _, err := admin.AckAlertKind(r.Context(), s.DB, actor(r), f.Get("kind"), s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/alerts", "alerts-seen")
}
