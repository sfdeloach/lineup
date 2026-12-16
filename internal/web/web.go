// Package web serves Lineup's pages: the confirm and release pages
// behind emailed links, position guides, and the administrator's
// lineup view.
package web

import (
	"bytes"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/sfdeloach/lineup/internal/bounce"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/totp"
	"github.com/sfdeloach/lineup/internal/unavail"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// pages are parsed once: each page template with the shared layout.
var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"action", "message", "filled", "guide"} {
		m[name] = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html"))
	}
	return m
}()

// Server holds what the handlers need.
type Server struct {
	DB  *sql.DB
	Now func() time.Time // defaults to time.Now
	Log *slog.Logger     // defaults to slog.Default()
	// BaseURL is where the site is served, such as https://lineup.example.org.
	// Over https the session cookie is Secure.
	BaseURL string
	// TrustedProxy is the address of the proxy in front (Caddy), whose
	// X-Forwarded-For names the client. Empty: none is trusted.
	TrustedProxy string
	// Bounces checks the bounce and complaint reports SNS posts for SES
	// (NOT-9). Nil: they are off, and the route answers 404.
	Bounces *bounce.Verifier
	// TOTP seals and opens administrators' authenticator secrets
	// (ACC-6). Nil: nobody can set up or use an app, and the app step
	// says so; serve never runs without it.
	TOTP *totp.Box

	routes        []route // registered by Handler, for the ACC-1 test
	signinLimiter *limiter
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
	mux.HandleFunc("POST /a/{token}/standby", s.standbyInstead)
	mux.HandleFunc("GET /guide/{code}", s.guide)
	if s.signinLimiter == nil {
		s.signinLimiter = newLimiter(signinLimit, signinWindow)
	}
	s.routes = nil
	s.signinRoutes(mux)
	s.dayRoutes(mux)
	s.lineupRoutes(mux)
	s.adminRoutes(mux)
	s.snsRoutes(mux)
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
	Call    *person.Person // the day-of lead to phone (CRC-7), or nil
}

// CallURL is the tap-to-call link for Call. The number is stored in
// E.164 form, checked on entry (OFF-1), so it is safe in a tel: URL.
func (d messageData) CallURL() template.URL {
	if d.Call == nil {
		return ""
	}
	return template.URL("tel:" + d.Call.Mobile)
}

// CallNumber is Call's number for reading, e.g. "(407) 555-0101".
func (d messageData) CallNumber() string {
	if d.Call == nil {
		return ""
	}
	return displayMobile(d.Call.Mobile)
}

// releasedLate is the page after a release made past the deadline
// (CRC-7): the man is asked to phone the day-of lead, whose number is
// shown under the narrow exception to ACC-7.
func releasedLate(v flow.View, heading string) messageData {
	d := messageData{Heading: heading, Detail: detail(v), Tone: "warn", Call: v.CallLead}
	if v.CallLead != nil {
		d.Body = "It's after the deadline, so the administrator and " + v.CallLead.Name +
			", the day-of lead, have been told by email. Please also phone " + v.CallLead.Name + " now so he can find someone."
	} else {
		d.Body = "It's after the deadline, so the administrator has been told by email and will find someone. Thank you for letting us know."
	}
	return d
}

func (s *Server) message(w http.ResponseWriter, status int, d messageData) {
	if d.Title == "" {
		d.Title = d.Heading
	}
	s.render(w, status, "message", d)
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	// The route, not the path: a path can hold a link's token.
	s.log().Error("request failed", "route", r.Pattern, "err", err)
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

// actionData is a link's page: what the link will do, and one button.
type actionData struct {
	Title  string
	Token  string
	Detail *notice.Notice
	Intro  string
	Button string
	Class  string // "confirm" (green) or "release" (red outline)
	Guide  bool   // link to the position guide
}

// actionPages says what each kind of link's page shows.
var actionPages = map[string]actionData{
	token.Confirm: {Title: "Confirm your position", Intro: "Press the button to confirm that you will serve.",
		Button: "Confirm: I will serve", Class: "confirm", Guide: true},
	token.Release: {Title: "Release your position", Intro: "If you can't serve, release the position so another officer can take it.",
		Button: "Release my position", Class: "release"},
	token.Claim: {Title: "Take this open position",
		Intro:  "The first officer to claim it gets it. Claiming it confirms that you will serve.",
		Button: "Yes, I'll take it", Class: "confirm", Guide: true},
	token.StandbyJoin: {Title: "Stand by for this service",
		Intro:  "If a position opens, standby men are offered it first. Standing by doesn't put you in a position, and you can withdraw at any time before the service.",
		Button: "Yes, I'll stand by", Class: "confirm"},
	token.StandbyWithdraw: {Title: "Withdraw from standby", Intro: "If you can't stand by after all, withdraw so another officer can take your place.",
		Button: "Withdraw from standby", Class: "release"},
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
		s.linkProblem(w, v, tok, v.Err)
		return
	}
	if v.Token.Action == token.Claim && v.Assignment.State != lineup.Open {
		s.claimTaken(w, v, tok)
		return
	}
	d, ok := actionPages[v.Token.Action]
	if !ok {
		s.serverError(w, r, fmt.Errorf("no page for %q links", v.Token.Action))
		return
	}
	d.Token, d.Detail = tok, detail(v)
	s.render(w, http.StatusOK, "action", d)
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
		s.linkProblem(w, v, r.PathValue("token"), err)
		return
	}
	d := detail(v)
	switch v.Token.Action {
	case token.Claim:
		s.message(w, http.StatusOK, messageData{
			Heading: "Thank you, the position is yours",
			Body:    "You're confirmed for this position. An email with your position and a link to release it, if you must, is on its way. Your position guide has your trays, sections and steps.",
			Detail:  d, Tone: "ok",
		})
		return
	case token.StandbyJoin:
		s.message(w, http.StatusOK, messageData{
			Heading: "Thank you, you're on standby",
			Body:    "If a position opens, you'll be among the first offered it, by email. A confirmation with a link to withdraw is on its way.",
			Detail:  d, Tone: "ok",
		})
		return
	case token.StandbyWithdraw:
		s.message(w, http.StatusOK, messageData{
			Heading: "You've withdrawn from standby",
			Body:    "You're no longer on standby for this service. Thank you for letting us know.",
			Detail:  d, Tone: "ok",
		})
		return
	}
	if v.Token.Action == token.Release && v.LateRelease {
		s.message(w, http.StatusOK, releasedLate(v, "Position released"))
		return
	}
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

// yours says where a position stands for the man a claim link was for,
// who now holds it: claimed (confirmed), or placed by the administrator
// and not yet confirmed (GEN-6, STB-7).
func yours(v flow.View) string {
	if v.Assignment.State == lineup.Assigned {
		return "This position is yours: the administrator has placed you in it. Please confirm it from the email you've been sent about it."
	}
	return "This position is yours, and you're confirmed. Thank you."
}

// claimData is the page for a claim link whose position is taken.
type claimData struct {
	messageData
	StandbyToken string // set when he may volunteer for standby instead
}

// claimTaken explains a claim link for a position that is no longer
// open: his own claim, or someone else's (CRC-8), with the offer to
// stand by instead when there is room.
func (s *Server) claimTaken(w http.ResponseWriter, v flow.View, tok string) {
	d := detail(v)
	if v.Assignment.OfficerID == v.Officer.ID {
		s.message(w, http.StatusOK, messageData{Heading: "Already done", Body: yours(v), Detail: d})
		return
	}
	c := claimData{messageData: messageData{Title: "Position filled", Heading: "This position has been filled",
		Body: "Another officer claimed it first. Thank you for offering.", Detail: d}}
	if v.CanStandby && v.Err == nil {
		c.Body += " This service could still use a standby man: if a position opens, standby men are offered it first."
		c.StandbyToken = tok
	}
	s.render(w, http.StatusOK, "filled", c)
}

// standbyInstead puts a late claimer on standby (CRC-8, STB-1).
func (s *Server) standbyInstead(w http.ResponseWriter, r *http.Request) {
	v, err := flow.StandbyInstead(r.Context(), s.DB, r.PathValue("token"), s.now())
	if err != nil {
		if !explainable(err) {
			s.serverError(w, r, err)
			return
		}
		if pv, perr := flow.Peek(r.Context(), s.DB, r.PathValue("token"), s.now()); perr == nil && pv.Token.ID != 0 {
			v = pv
		}
		s.linkProblem(w, v, r.PathValue("token"), err)
		return
	}
	s.message(w, http.StatusOK, messageData{
		Heading: "Thank you, you're on standby",
		Body:    "If a position opens, you'll be among the first offered it, by email. A confirmation with a link to withdraw is on its way.",
		Detail:  detail(v), Tone: "ok",
	})
}

// explainable reports whether err is a reason a link can't be used, as
// opposed to a fault.
func explainable(err error) bool {
	for _, e := range []error{token.ErrInvalid, token.ErrUsed, token.ErrExpired, token.ErrRevoked,
		lineup.ErrNotHolder, lineup.ErrBadState, lineup.ErrServiceCancelled,
		lineup.ErrFilled, lineup.ErrFrozen, lineup.ErrAlreadyServing, flow.ErrCannotClaim,
		standby.ErrFull, standby.ErrServing, standby.ErrIneligible, standby.ErrAlready, standby.ErrNotOnList, standby.ErrClosed,
		unavail.ErrUnavailable} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// linkProblem explains why a link can't be used.
func (s *Server) linkProblem(w http.ResponseWriter, v flow.View, tok string, err error) {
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
		case v.Token.Action == token.Release && v.Assignment.OfficerID != v.Officer.ID && v.LateRelease:
			s.message(w, http.StatusOK, releasedLate(v, "Already released"))
			return
		case v.Token.Action == token.Release && v.Assignment.OfficerID != v.Officer.ID:
			body = "You've already released this position. Nothing more to do."
		case v.Token.Action == token.Claim && v.Assignment.OfficerID == v.Officer.ID:
			body = yours(v)
		case v.Token.Action == token.Claim && v.OnStandby:
			body = "You're on standby for this service. Thank you."
		case v.Token.Action == token.StandbyJoin && v.OnStandby:
			body = "You're on standby for this service. Thank you."
		case v.Token.Action == token.StandbyWithdraw && !v.OnStandby:
			body = "You've already withdrawn from standby. Nothing more to do."
		}
		s.message(w, http.StatusOK, messageData{Heading: "Already done", Body: body, Detail: d})
	case errors.Is(err, lineup.ErrFilled):
		if v.Token.ID != 0 {
			s.claimTaken(w, v, tok)
			return
		}
		s.message(w, http.StatusConflict, messageData{Heading: "This position has been filled",
			Body: "Another officer claimed it first. Thank you for offering.", Detail: d})
	case v.Token.Action == token.Claim && (errors.Is(err, token.ErrExpired) || errors.Is(err, lineup.ErrFrozen)):
		s.message(w, http.StatusGone, messageData{
			Heading: "Claims have closed",
			Body:    "The deadline has passed and the lineup is now final, so positions can't be claimed. Thank you for offering.",
			Detail:  d, Tone: "warn",
		})
	case errors.Is(err, lineup.ErrAlreadyServing):
		s.message(w, http.StatusConflict, messageData{Heading: "You're serving in this service",
			Body: "You already have a position in this service, so you can't take a second one.", Detail: d, Tone: "warn"})
	case errors.Is(err, unavail.ErrUnavailable):
		s.message(w, http.StatusConflict, messageData{Heading: "You're marked unavailable",
			Body:   "The administrator has you down as unavailable for this service, so you can't take a position or stand by in it. If that has changed, please reply to your email.",
			Detail: d, Tone: "warn"})
	case errors.Is(err, flow.ErrCannotClaim):
		s.message(w, http.StatusConflict, messageData{Heading: "This position isn't open to you",
			Body: "Please reply to your email if you have a question.", Detail: d, Tone: "warn"})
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
	case errors.Is(err, standby.ErrFull):
		s.message(w, http.StatusConflict, messageData{
			Heading: "Standby is full",
			Body:    "Thank you for offering. This service already has all the standby men it needs. Your link still works if a place opens before the service.",
			Detail:  d, Tone: "warn",
		})
	case errors.Is(err, standby.ErrAlready):
		s.message(w, http.StatusOK, messageData{Heading: "Already on standby",
			Body: "You're on standby for this service. Thank you.", Detail: d})
	case errors.Is(err, standby.ErrServing):
		s.message(w, http.StatusConflict, messageData{Heading: "You're serving in this service",
			Body: "You already have a position in this service, so you can't also stand by for it.", Detail: d, Tone: "warn"})
	case errors.Is(err, standby.ErrNotOnList):
		s.message(w, http.StatusOK, messageData{Heading: "Not on standby",
			Body: "You're not on standby for this service, so there's nothing to withdraw.", Detail: d})
	case errors.Is(err, standby.ErrClosed), errors.Is(err, standby.ErrIneligible):
		s.message(w, http.StatusConflict, messageData{Heading: "Standby isn't open to you",
			Body:   "Standby sign-up for this service is closed, or isn't open to you. Please reply to your email if you have a question.",
			Detail: d, Tone: "warn"})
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
