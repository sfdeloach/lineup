package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
)

// The sign-in pages (ACC-4, ACC-6, ACC-9):
//
//	GET  /signin              ask for a link: one email field
//	POST /signin              the same answer whether or not the address is known
//	GET  /signin/{token}      the link from the email: "Sign in as …" and a button (changes nothing)
//	POST /signin/{token}      the button: uses up the link and starts a session
//	GET  /signin/code         an administrator's authenticator-app code
//	GET  /signin/recovery     or one of his recovery codes
//	GET  /signin/enrol        setting up his app, the first time
//	GET  /me                  his own page (CRC-11, ACC-10)
//	POST /signout, /signout/all

const (
	// signinLimit requests for links from one IP address per signinWindow.
	signinLimit  = 10
	signinWindow = 15 * time.Minute
)

// routeKind says what a route needs, for the ACC-1 route table test.
type routeKind string

const (
	routePublic   routeKind = "public"    // anyone
	routeSignedIn routeKind = "signed-in" // a session
	routeAdmin    routeKind = "admin"     // a session, administrator, app code passed
	routeDay      routeKind = "day"       // a session; the service's day-of lead, an administrator, or a viewer to look
	routeLineup   routeKind = "lineup"    // a session; anyone who may view lineups, a deacon an evening service only under ACC-2
)

type route struct {
	Pattern string
	Kind    routeKind
}

func (s *Server) signinRoutes(mux *http.ServeMux) {
	cop := http.NewCrossOriginProtection()
	pub := func(pattern string, h http.HandlerFunc) {
		s.routes = append(s.routes, route{pattern, routePublic})
		mux.Handle(pattern, cop.Handler(s.session(h)))
	}
	in := func(pattern string, h http.HandlerFunc) {
		s.routes = append(s.routes, route{pattern, routeSignedIn})
		mux.Handle(pattern, cop.Handler(s.signedIn(h)))
	}
	pub("GET /{$}", s.home)
	pub("GET /signin", s.signinPage)
	pub("POST /signin", s.signinRequest)
	pub("GET /signin/{token}", s.signinLink)
	pub("POST /signin/{token}", s.signinUse)
	in("GET /signin/code", s.codePage)
	in("POST /signin/code", s.codeSubmit)
	in("GET /signin/recovery", s.recoveryPage)
	in("POST /signin/recovery", s.recoverySubmit)
	in("GET /signin/enrol", s.enrolPage)
	in("POST /signin/enrol/start", s.enrolStart)
	in("POST /signin/enrol", s.enrolSubmit)
	in("GET /me", s.me)
	in("POST /me/recovery-codes", s.meCodes)
	in("POST /signout", s.signout)
	in("POST /signout/all", s.signoutAll)
}

// home sends each person to his own starting page.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	switch u := user(r); {
	case u == nil:
		http.Redirect(w, r, "/signin", http.StatusSeeOther)
	case u.Admin():
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/me", http.StatusSeeOther)
	}
}

// after is where to go once signed in: next if it is a page on this
// site, else home.
func after(next string) string {
	if n := auth.SafeNext(next); n != "" {
		return n
	}
	return "/"
}

func withNext(path, next string) string {
	if n := auth.SafeNext(next); n != "" {
		return path + "?next=" + url.QueryEscape(n)
	}
	return path
}

type signinData struct {
	Page
	Next  string
	Email string // the address typed, on the page after asking
}

func (s *Server) signinPage(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	if user(r) != nil {
		http.Redirect(w, r, after(next), http.StatusSeeOther)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "signin", &signinData{Page: s.page(r, "Sign in", ""), Next: auth.SafeNext(next)})
}

// signinRequest asks for a link. The answer doesn't depend on whether
// the address belongs to anyone, so it can't be used to find out
// (ACC-4).
func (s *Server) signinRequest(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "email", "next")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	d := &signinData{Page: s.page(r, "Sign in", ""), Next: auth.SafeNext(f.Get("next"))}
	d.Form = f
	if !s.signinLimiter.allow(s.clientIP(r), s.now()) {
		s.log().Warn("sign-in requests limited", "scope", "connection") // no IP in the log
		d.Problem = "There have been too many sign-in requests from this connection. Wait 15 minutes, then try again."
		s.renderAdmin(w, r, http.StatusTooManyRequests, "signin", d)
		return
	}
	if !officer.ValidEmail(f.Get("email")) {
		f.Problems.Add("email", "Enter your email address, such as name@example.org.")
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "signin", d)
		return
	}
	if err := auth.Request(r.Context(), s.DB, f.Get("email"), d.Next, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Title, d.Form, d.Email = "Check your email", nil, f.Get("email")
	s.renderAdmin(w, r, http.StatusOK, "signin-sent", d)
}

// linkProblem explains a sign-in link that can't be used.
func (s *Server) signinLinkProblem(w http.ResponseWriter, r *http.Request, err error) {
	m := &accountMessage{LinkHref: "/signin", LinkText: "Ask for a new sign-in link"}
	status := http.StatusGone
	switch {
	case errors.Is(err, auth.ErrUsed):
		m.Title = "This sign-in link has been used"
		m.Body = "Each link works once. If you've just signed in on this device, carry on; otherwise ask for a new link."
	case errors.Is(err, auth.ErrExpired):
		m.Title = "This sign-in link has run out"
		m.Body = "Sign-in links work for 15 minutes. Ask for a new one."
	default:
		m.Title = "This sign-in link doesn't work"
		m.Body = "Check that you opened the whole link from the email, or ask for a new one."
		status = http.StatusNotFound
	}
	s.renderAdmin(w, r, status, "account-message", m)
}

type signinLinkData struct {
	Page
	Name   string
	Action string
}

// signinLink is what opening the emailed link shows. It changes
// nothing (ACC-5): email scanners that open links can't sign anyone in.
func (s *Server) signinLink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tok := r.PathValue("token")
	l, err := auth.LookupLink(ctx, s.DB, tok, s.now())
	if err == nil {
		var ok bool
		if ok, err = auth.MaySignIn(ctx, s.DB, l.Person); err == nil && !ok {
			err = auth.ErrInvalid
		}
	}
	if err != nil && !errors.Is(err, auth.ErrInvalid) && !errors.Is(err, auth.ErrUsed) && !errors.Is(err, auth.ErrExpired) {
		s.serverError(w, r, err)
		return
	}
	if err != nil {
		s.signinLinkProblem(w, r, err)
		return
	}
	p, err := person.Lookup(ctx, s.DB, l.Person)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "signin-link", &signinLinkData{Page: s.page(r, "Sign in", ""),
		Name: p.Name, Action: "/signin/" + tok})
}

// signinUse is the button on the link's page: it uses up the link and
// starts a session. An administrator goes on to his app code, or to
// set up his app the first time (ACC-6).
func (s *Server) signinUse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	defer tx.Rollback()
	l, err := auth.ConsumeLink(ctx, tx, r.PathValue("token"), now)
	if err == nil {
		var ok bool
		if ok, err = auth.MaySignIn(ctx, tx, l.Person); err == nil && !ok {
			err = auth.ErrInvalid
		}
	}
	if errors.Is(err, auth.ErrInvalid) || errors.Is(err, auth.ErrUsed) || errors.Is(err, auth.ErrExpired) {
		s.signinLinkProblem(w, r, err)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if old := user(r); old != nil { // someone else signed in on this browser
		if err := auth.End(ctx, tx, old.Session.ID); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	raw, sess, err := auth.Start(ctx, tx, l.Person, now)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	isAdmin, err := access.Has(ctx, tx, l.Person, access.Admin)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	next := after(l.Next)
	if isAdmin {
		enrolled, err := auth.Enrolled(ctx, tx, l.Person)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		next = withNext("/signin/code", l.Next)
		if !enrolled {
			if _, err := auth.StartEnrol(ctx, tx, s.TOTP, l.Person, now); err != nil {
				if !s.keyTrouble(w, r, l.Person, false, err) {
					s.serverError(w, r, err)
				}
				return
			}
			next = withNext("/signin/enrol", l.Next)
		}
	}
	if err := tx.Commit(); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.setSessionCookie(w, raw, sess.ExpiresAt)
	s.log().Info("signed in", "who", l.Person.String())
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// mfaGate is shared by the code, recovery and enrol pages: they are for
// an administrator who hasn't passed the step yet in this session. It
// redirects anyone else and reports whether the page should go on.
func (s *Server) mfaGate(w http.ResponseWriter, r *http.Request, wantEnrolled bool) bool {
	u := user(r)
	next := r.URL.Query().Get("next")
	if r.Method == http.MethodPost {
		next = r.PostForm.Get("next")
	}
	if !u.Admin() || u.Session.MFA {
		http.Redirect(w, r, after(next), http.StatusSeeOther)
		return false
	}
	enrolled, err := auth.Enrolled(r.Context(), s.DB, u.Person.Ref)
	if err != nil {
		s.serverError(w, r, err)
		return false
	}
	if enrolled != wantEnrolled {
		path := "/signin/enrol"
		if enrolled {
			path = "/signin/code"
		}
		http.Redirect(w, r, withNext(path, next), http.StatusSeeOther)
		return false
	}
	return true
}

// keyGate shows the key-trouble page, before a code is typed, when the
// server's TOTP key can't open the administrator's app. enrolled says
// whether he has one (so recovery codes to offer). It reports whether
// the page should go on.
func (s *Server) keyGate(w http.ResponseWriter, r *http.Request, enrolled bool) bool {
	p := user(r).Person.Ref
	err := auth.CheckKey(r.Context(), s.DB, s.TOTP, p)
	if err == nil {
		return true
	}
	if !s.keyTrouble(w, r, p, enrolled, err) {
		s.serverError(w, r, err)
	}
	return false
}

// keyTrouble answers 503 with a page saying what to do when err means
// the server has no TOTP key, or a key that didn't seal this person's
// app (ACC-6). Nobody is let through. It reports whether it answered.
// The log names the person by reference only.
func (s *Server) keyTrouble(w http.ResponseWriter, r *http.Request, p person.Ref, enrolled bool, err error) bool {
	if !errors.Is(err, auth.ErrNoKey) && !errors.Is(err, totp.ErrOtherKey) && !errors.Is(err, totp.ErrSealed) {
		return false
	}
	s.log().Error("authenticator app can't be checked: wrong or missing TOTP key", "who", p.String(), "err", err)
	m := &accountMessage{Page: s.page(r, "Your authenticator app can't be checked", ""),
		Body: "Lineup can't check authenticator apps on this server just now, so you can't finish signing in with one. " +
			"Another administrator can reset your app, or someone with access to the server can run 'lineup totp reset' " +
			"with your address; you then set it up again at your next sign-in."}
	if enrolled {
		m.Body = "Lineup can't check your authenticator app on this server just now. You can still use one of your printed recovery codes. " +
			"Otherwise another administrator can reset your app, or someone with access to the server can run 'lineup totp reset' " +
			"with your address; you then set it up again at your next sign-in."
		m.LinkHref, m.LinkText = "/signin/recovery", "Use a recovery code"
	}
	s.renderAdmin(w, r, http.StatusServiceUnavailable, "account-message", m)
	return true
}

// codeData is the page for an app code or a recovery code.
type codeData struct {
	Page
	Next string
}

func (s *Server) codePage(w http.ResponseWriter, r *http.Request) {
	if s.mfaGate(w, r, true) && s.keyGate(w, r, true) {
		s.renderAdmin(w, r, http.StatusOK, "signin-code", &codeData{Page: s.page(r, "Enter your code", ""),
			Next: auth.SafeNext(r.URL.Query().Get("next"))})
	}
}

func (s *Server) recoveryPage(w http.ResponseWriter, r *http.Request) {
	if s.mfaGate(w, r, true) {
		s.renderAdmin(w, r, http.StatusOK, "signin-recovery", &codeData{Page: s.page(r, "Use a recovery code", ""),
			Next: auth.SafeNext(r.URL.Query().Get("next"))})
	}
}

// pass records the second step in q (the session gets a new ID and an
// administrator's lifetimes) and returns the request with the new
// session. Call finishPass once q is committed.
func (s *Server) pass(r *http.Request, q auth.Querier) (*http.Request, error) {
	u := user(r)
	raw, sess, err := auth.PassMFA(r.Context(), q, u.Session, s.now())
	if err != nil {
		return r, err
	}
	nu := *u
	nu.Raw, nu.Session = raw, sess
	return r.WithContext(context.WithValue(r.Context(), userKey{}, &nu)), nil
}

// finishPass sets the new session's cookie.
func (s *Server) finishPass(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	s.setSessionCookie(w, u.Raw, u.Session.ExpiresAt)
	s.log().Info("passed the app step", "who", u.Person.Ref.String())
}

// wrongCode counts a wrong code, then shows the form again (again). At
// the fifth the session ends instead, and the person must ask for a new
// link.
func (s *Server) wrongCode(w http.ResponseWriter, r *http.Request, again func()) {
	u := user(r)
	ended, err := auth.Failed(r.Context(), s.DB, u.Session.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !ended {
		again()
		return
	}
	s.clearSessionCookie(w)
	s.log().Warn("too many wrong codes; signed out", "who", u.Person.Ref.String())
	s.renderAdmin(w, r.WithContext(context.WithValue(r.Context(), userKey{}, (*signedInUser)(nil))),
		http.StatusForbidden, "account-message", &accountMessage{
			Page:     Page{Title: "Too many wrong codes"},
			Body:     "For safety you've been signed out. Ask for a new sign-in link, then try again.",
			LinkHref: "/signin", LinkText: "Ask for a new sign-in link"})
}

func (s *Server) codeSubmit(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "code", "next")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if !s.mfaGate(w, r, true) || !s.keyGate(w, r, true) {
		return
	}
	d := &codeData{Page: s.page(r, "Enter your code", ""), Next: auth.SafeNext(f.Get("next"))}
	d.Form = f
	refuse := func(msg string) {
		f.Problems.Add("code", msg)
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "signin-code", d)
	}
	if totp.Clean(f.Get("code")) == "" {
		refuse("Enter the 6-digit code from your authenticator app.")
		return
	}
	var ok bool
	err = inTx(r, s.DB, func(tx *sql.Tx) error {
		if ok, err = auth.CheckCode(r.Context(), tx, s.TOTP, user(r).Person.Ref, f.Get("code"), s.now()); err != nil || !ok {
			return err
		}
		r, err = s.pass(r, tx)
		return err
	})
	if err != nil {
		if !s.keyTrouble(w, r, user(r).Person.Ref, true, err) {
			s.serverError(w, r, err)
		}
		return
	}
	if !ok {
		s.wrongCode(w, r, func() {
			refuse("That code isn't right. Type the 6 digits your app shows for Lineup now: they change every 30 seconds.")
		})
		return
	}
	s.finishPass(w, r)
	http.Redirect(w, r, afterAdmin(d.Next), http.StatusSeeOther)
}

// afterAdmin is where an administrator goes after the app step.
func afterAdmin(next string) string {
	if n := auth.SafeNext(next); n != "" {
		return n
	}
	return "/admin"
}

func (s *Server) recoverySubmit(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "code", "next")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if !s.mfaGate(w, r, true) {
		return
	}
	d := &codeData{Page: s.page(r, "Use a recovery code", ""), Next: auth.SafeNext(f.Get("next"))}
	d.Form = f
	refuse := func(msg string) {
		f.Problems.Add("code", msg)
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "signin-recovery", d)
	}
	if totp.Clean(f.Get("code")) == "" {
		refuse("Enter one of your recovery codes, such as abcde-fghij.")
		return
	}
	ctx, u, now := r.Context(), user(r), s.now()
	var ok bool
	err = inTx(r, s.DB, func(tx *sql.Tx) error {
		var left int
		if left, ok, err = auth.UseRecovery(ctx, tx, u.Person.Ref, f.Get("code"), now); err != nil || !ok {
			return err
		}
		key := fmt.Sprintf("%d-%d", u.Session.ID, now.UnixNano())
		if err := notice.EnqueueRecoveryUsed(ctx, tx, u.Person.Ref, left, key, now); err != nil {
			return err
		}
		r, err = s.pass(r, tx)
		return err
	})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !ok {
		s.wrongCode(w, r, func() {
			refuse("That isn't one of your unused recovery codes. Check it against your printed list.")
		})
		return
	}
	s.finishPass(w, r)
	http.Redirect(w, r, afterAdmin(d.Next), http.StatusSeeOther)
}

// enrolData is the page for setting up an authenticator app.
type enrolData struct {
	Page
	Next   string
	Secret string       // grouped for typing; "" before he starts
	URI    template.URL // the otpauth:// link, for a phone
}

func (s *Server) enrolPage(w http.ResponseWriter, r *http.Request) {
	if !s.mfaGate(w, r, false) || !s.keyGate(w, r, false) {
		return
	}
	d, err := s.enrolData(r, r.URL.Query().Get("next"))
	if err != nil {
		if !s.keyTrouble(w, r, user(r).Person.Ref, false, err) {
			s.serverError(w, r, err)
		}
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "signin-enrol", d)
}

func (s *Server) enrolData(r *http.Request, next string) (*enrolData, error) {
	u := user(r)
	d := &enrolData{Page: s.page(r, "Set up your authenticator app", ""), Next: auth.SafeNext(next)}
	secret, ok, err := auth.Pending(r.Context(), s.DB, s.TOTP, u.Person.Ref)
	if err != nil || !ok {
		return d, err
	}
	d.Secret = totp.Grouped(secret)
	// Built here from a fixed scheme and an encoded secret, so safe as a URL.
	d.URI = template.URL(totp.URI(secret, "Lineup", u.Person.Name))
	return d, nil
}

func (s *Server) enrolStart(w http.ResponseWriter, r *http.Request) {
	if !s.mfaGate(w, r, false) {
		return
	}
	if _, err := auth.StartEnrol(r.Context(), s.DB, s.TOTP, user(r).Person.Ref, s.now()); err != nil {
		if !s.keyTrouble(w, r, user(r).Person.Ref, false, err) {
			s.serverError(w, r, err)
		}
		return
	}
	http.Redirect(w, r, withNext("/signin/enrol", r.PostForm.Get("next")), http.StatusSeeOther)
}

// codesData shows a new set of recovery codes, once.
type codesData struct {
	Page
	Codes []string
	Next  string
}

func (s *Server) enrolSubmit(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "code", "next")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if !s.mfaGate(w, r, false) || !s.keyGate(w, r, false) {
		return
	}
	d, err := s.enrolData(r, f.Get("next"))
	if err != nil {
		if !s.keyTrouble(w, r, user(r).Person.Ref, false, err) {
			s.serverError(w, r, err)
		}
		return
	}
	if d.Secret == "" { // nothing being set up: start again
		http.Redirect(w, r, withNext("/signin/enrol", d.Next), http.StatusSeeOther)
		return
	}
	d.Form = f
	refuse := func(msg string) {
		f.Problems.Add("code", msg)
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "signin-enrol", d)
	}
	if totp.Clean(f.Get("code")) == "" {
		refuse("Enter the 6-digit code your app shows for Lineup.")
		return
	}
	var codes []string
	var ok bool
	err = inTx(r, s.DB, func(tx *sql.Tx) error {
		if codes, ok, err = auth.ConfirmEnrol(r.Context(), tx, s.TOTP, user(r).Person.Ref, f.Get("code"), s.now()); err != nil || !ok {
			return err
		}
		r, err = s.pass(r, tx)
		return err
	})
	if err != nil {
		if !s.keyTrouble(w, r, user(r).Person.Ref, false, err) {
			s.serverError(w, r, err)
		}
		return
	}
	if !ok {
		s.wrongCode(w, r, func() {
			refuse("That code isn't right. Check the key was typed exactly, then type the code your app shows now.")
		})
		return
	}
	s.finishPass(w, r)
	s.renderAdmin(w, r, http.StatusOK, "signin-codes", &codesData{Page: s.page(r, "Your recovery codes", ""),
		Codes: codes, Next: afterAdmin(d.Next)})
}

// inTx runs fn in a transaction, committing if it succeeds.
func inTx(r *http.Request, d *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) signout(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	if err := auth.End(r.Context(), s.DB, u.Session.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.clearSessionCookie(w)
	s.log().Info("signed out", "who", u.Person.Ref.String())
	redirect(w, r, "/signin", "signed-out")
}

func (s *Server) signoutAll(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	n, err := auth.EndAll(r.Context(), s.DB, u.Person.Ref)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.clearSessionCookie(w)
	s.log().Info("signed out everywhere", "who", u.Person.Ref.String(), "sessions", n)
	redirect(w, r, "/signin", "signed-out-all")
}
