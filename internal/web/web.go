// Package web serves Lineup's pages: the confirm and release pages
// behind emailed links, position guides, and the administrator's
// lineup view.
package web

import (
	"bytes"
	"database/sql"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/token"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// pages are parsed once: each page template with the shared layout.
var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"action", "message", "guide", "admin"} {
		m[name] = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html"))
	}
	return m
}()

// Server holds what the handlers need.
type Server struct {
	DB  *sql.DB
	Now func() time.Time // defaults to time.Now
	Log *slog.Logger     // defaults to slog.Default()
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Handler returns the HTTP handler for all of Lineup's pages.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a/{token}", s.actionPage)
	mux.HandleFunc("POST /a/{token}", s.actionSubmit)
	mux.HandleFunc("GET /guide/{code}", s.guide)
	mux.Handle("GET /admin", localOnly(http.HandlerFunc(s.admin)))
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	return secureHeaders(mux)
}

// secureHeaders applies to every response. Action links carry their
// token in the URL, so pages must never leak it through the Referer
// header or a shared cache.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

// localOnly refuses requests that don't come from this machine. The
// administrator page has no sign-in yet (ACC-4, ACC-6 come later), so
// it is a development stub reachable only locally.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// render writes a page, or a plain 500 if the template fails.
func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	var b bytes.Buffer
	if err := pages[page].ExecuteTemplate(&b, "layout", data); err != nil {
		s.log().Error("render", "page", page, "err", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// messageData is a page that only says something.
type messageData struct {
	Title   string
	Heading string
	Body    string
	Detail  *notice.Notice // the position concerned, if known
	Tone    string         // "ok", "warn" or "" (neutral)
}

func (s *Server) message(w http.ResponseWriter, status int, d messageData) {
	if d.Title == "" {
		d.Title = d.Heading
	}
	s.render(w, status, "message", d)
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	s.log().Error("request failed", "path", r.URL.Path, "err", err)
	s.message(w, http.StatusInternalServerError, messageData{
		Heading: "Something went wrong",
		Body:    "Please try again in a few minutes. If it keeps happening, reply to the email you received.",
		Tone:    "warn",
	})
}

// detail turns a link's view into display fields.
func detail(v flow.View) *notice.Notice {
	starts, _ := v.Service.StartsAt()
	return &notice.Notice{To: person.FromOfficer(v.Officer), Service: v.Service, StartsAt: starts, Position: v.Assignment.Position}
}

// actionData is the confirm or release page.
type actionData struct {
	Title   string
	Release bool
	Token   string
	Detail  *notice.Notice
}

// actionPage shows what a link will do, with one button to do it.
// Opening it changes nothing (ACC-5).
func (s *Server) actionPage(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	v, err := flow.Peek(r.Context(), s.DB, tok, s.now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if v.Err != nil {
		s.linkProblem(w, v, v.Err)
		return
	}
	release := v.Token.Action == token.Release
	title := "Confirm your position"
	if release {
		title = "Release your position"
	}
	s.render(w, http.StatusOK, "action", actionData{Title: title, Release: release, Token: tok, Detail: detail(v)})
}

// actionSubmit makes the change, once (ACC-5).
func (s *Server) actionSubmit(w http.ResponseWriter, r *http.Request) {
	v, err := flow.Apply(r.Context(), s.DB, r.PathValue("token"), s.now())
	if err != nil {
		if !explainable(err) {
			s.serverError(w, r, err)
			return
		}
		// Re-read what the link is about so the page can say what happened.
		if pv, perr := flow.Peek(r.Context(), s.DB, r.PathValue("token"), s.now()); perr == nil && pv.Token.ID != 0 {
			v = pv
		}
		s.linkProblem(w, v, err)
		return
	}
	d := detail(v)
	if v.Token.Action == token.Release {
		s.message(w, http.StatusOK, messageData{
			Heading: "Position released",
			Body:    "Thank you for letting us know. You are no longer scheduled for this position, and it is now open for another officer. A confirmation email is on its way.",
			Detail:  d, Tone: "ok",
		})
		return
	}
	s.message(w, http.StatusOK, messageData{
		Heading: "Thank you, you're confirmed",
		Body:    "You're confirmed for this position. Your position guide has your trays, sections and steps.",
		Detail:  d, Tone: "ok",
	})
}

// explainable reports whether err is a reason a link can't be used, as
// opposed to a fault.
func explainable(err error) bool {
	for _, e := range []error{token.ErrInvalid, token.ErrUsed, token.ErrExpired, token.ErrRevoked,
		lineup.ErrNotHolder, lineup.ErrBadState, lineup.ErrServiceCancelled} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// linkProblem explains why a link can't be used.
func (s *Server) linkProblem(w http.ResponseWriter, v flow.View, err error) {
	var d *notice.Notice
	if v.Token.ID != 0 {
		d = detail(v)
	}
	switch {
	case errors.Is(err, token.ErrInvalid):
		s.message(w, http.StatusNotFound, messageData{
			Heading: "Link not recognized",
			Body:    "This link isn't one we recognize. Please open it straight from your email, and check that the whole link was copied.",
			Tone:    "warn",
		})
	case errors.Is(err, token.ErrUsed):
		// Already done: say where things stand now.
		body := "This link has already been used."
		switch {
		case v.Token.Action == token.Confirm && v.Assignment.OfficerID == v.Officer.ID && v.Assignment.State == lineup.Confirmed:
			body = "You've already confirmed this position. Thank you."
		case v.Token.Action == token.Release && v.Assignment.OfficerID != v.Officer.ID:
			body = "You've already released this position. Nothing more to do."
		}
		s.message(w, http.StatusOK, messageData{Heading: "Already done", Body: body, Detail: d})
	case errors.Is(err, token.ErrExpired):
		s.message(w, http.StatusGone, messageData{
			Heading: "This link has expired",
			Body:    "Links stop working when the service starts. If something has changed, please reply to your email.",
			Detail:  d, Tone: "warn",
		})
	case errors.Is(err, token.ErrRevoked), errors.Is(err, lineup.ErrNotHolder), errors.Is(err, lineup.ErrBadState):
		s.message(w, http.StatusConflict, messageData{
			Heading: "This link no longer applies",
			Body:    "This position is no longer assigned to you, or it has changed since the email was sent. Please reply to your email if you have a question.",
			Detail:  d, Tone: "warn",
		})
	case errors.Is(err, lineup.ErrServiceCancelled):
		s.message(w, http.StatusGone, messageData{
			Heading: "Service cancelled",
			Body:    "This service has been cancelled, so there's nothing to confirm or release.",
			Detail:  d, Tone: "warn",
		})
	default:
		s.message(w, http.StatusInternalServerError, messageData{
			Heading: "Something went wrong",
			Body:    "Please try again in a few minutes. If it keeps happening, reply to your email.",
			Tone:    "warn",
		})
	}
}
