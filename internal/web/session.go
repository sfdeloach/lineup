package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/person"
)

// Signing in and sessions (ACC-4, ACC-6, ACC-9).
//
//   - session reads the cookie on the routes that need it and puts the
//     signed-in person in the request context. Who he is and what roles
//     he holds are read again on every request, so deactivating him or
//     revoking a role takes effect at once.
//   - signedIn sends anyone not signed in to the sign-in page, and
//     refuses a POST without the session's form token (CSRF).
//   - adminOnly also needs the administrator role and the
//     authenticator-app step passed in this session.

// signedInUser is the person signed in on this request.
type signedInUser struct {
	Raw     string // the session's secret ID, from the cookie
	Session auth.Session
	Person  person.Person
	Roles   []access.Role
}

// Admin reports whether he holds the administrator role.
func (u *signedInUser) Admin() bool { return slices.Contains(u.Roles, access.Admin) }

// Lineups reports whether he may see the lineup pages (SPEC §4).
func (u *signedInUser) Lineups() bool { return access.Allowed(u.Roles, access.ViewLineup) }

type userKey struct{}

// user is the signed-in person, or nil.
func user(r *http.Request) *signedInUser {
	u, _ := r.Context().Value(userKey{}).(*signedInUser)
	return u
}

// secure reports whether the site is served over HTTPS, as it is in
// production behind Caddy. The cookie is then Secure and uses the
// __Host- prefix, which browsers accept only from a secure page, for
// the whole site, with no Domain.
func (s *Server) secure() bool { return strings.HasPrefix(s.BaseURL, "https://") }

func (s *Server) cookieName() string {
	if s.secure() {
		return "__Host-lineup"
	}
	return "lineup_session"
}

func (s *Server) setSessionCookie(w http.ResponseWriter, raw string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: raw, Path: "/", Expires: expires,
		HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode})
}

// session loads the signed-in person, if there is one. A cookie for a
// session that has ended, or for someone who may no longer sign in, is
// cleared.
func (s *Server) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(s.cookieName())
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		u, err := s.loadUser(r.Context(), c.Value)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if u == nil {
			s.clearSessionCookie(w)
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	})
}

// loadUser returns the person signed in with a session ID, or nil.
func (s *Server) loadUser(ctx context.Context, raw string) (*signedInUser, error) {
	sess, err := auth.Lookup(ctx, s.DB, raw, s.now())
	if errors.Is(err, auth.ErrInvalid) || errors.Is(err, auth.ErrExpired) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	roles, err := access.Roles(ctx, s.DB, sess.Person)
	if err != nil {
		return nil, err
	}
	if !access.Allowed(roles, access.SignIn) {
		// Deactivated, or no role left: the session ends (ACC-9).
		return nil, auth.End(ctx, s.DB, sess.ID)
	}
	p, err := person.Lookup(ctx, s.DB, sess.Person)
	if err != nil {
		return nil, err
	}
	return &signedInUser{Raw: raw, Session: sess, Person: p, Roles: roles}, nil
}

// signInURL is the sign-in page, returning to the page asked for.
func signInURL(r *http.Request) string {
	if r.Method != http.MethodGet {
		return "/signin"
	}
	if next := auth.SafeNext(r.URL.RequestURI()); next != "" && next != "/" {
		return "/signin?next=" + url.QueryEscape(next)
	}
	return "/signin"
}

// signedIn lets through only a signed-in person, and on a POST only
// with the session's form token (CSRF). Every form on a signed-in page
// carries the token through the "csrf" template.
func (s *Server) signedIn(next http.Handler) http.Handler {
	return s.session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := user(r)
		if u == nil {
			http.Redirect(w, r, signInURL(r), http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseForm(); err != nil || !auth.CheckCSRF(u.Raw, r.PostForm.Get("csrf")) {
				s.forbidden(w, r, "This form is out of date",
					"Go back, reload the page and try again. If you signed out or in again in another tab, that's why.")
				return
			}
		}
		next.ServeHTTP(w, r)
	}))
}

// adminOnly guards every admin route (ACC-1, ACC-6):
//   - http.CrossOriginProtection: a POST that another site's page sends
//     from the same browser is refused;
//   - a signed-in session and, on a POST, its form token (signedIn);
//   - the administrator role, and the authenticator-app step passed in
//     this session;
//   - the signed-in person as the actor for the audit log (ACC-8).
func (s *Server) adminOnly(h http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	return cop.Handler(s.signedIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := user(r)
		if !u.Admin() {
			s.forbidden(w, r, "This page is for administrators",
				"You're signed in, but these pages are only for Lineup's administrators.")
			return
		}
		if !u.Session.MFA {
			http.Redirect(w, r, s.mfaURL(r, u), http.StatusSeeOther)
			return
		}
		a := admin.Actor{By: u.Person.Ref.String()}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
	})))
}

// mfaURL is the authenticator-app step for an administrator signed in
// by link: the code prompt, or setting up his app if he hasn't yet.
func (s *Server) mfaURL(r *http.Request, u *signedInUser) string {
	path := "/signin/code"
	if ok, err := auth.Enrolled(r.Context(), s.DB, u.Person.Ref); err == nil && !ok {
		path = "/signin/enrol"
	}
	next := ""
	if r.Method == http.MethodGet {
		next = auth.SafeNext(r.URL.RequestURI())
	}
	if next != "" {
		return path + "?next=" + url.QueryEscape(next)
	}
	return path
}

// forbidden answers 403 with a page that says why.
func (s *Server) forbidden(w http.ResponseWriter, r *http.Request, heading, body string) {
	s.renderAdmin(w, r, http.StatusForbidden, "account-message", &accountMessage{
		Page: Page{Title: heading}, Body: body})
}

// accountMessage is a signed-in or sign-in page that only says
// something, with an optional link onward.
type accountMessage struct {
	Page
	Body     string
	LinkHref string
	LinkText string
}
