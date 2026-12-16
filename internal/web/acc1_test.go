package web_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/web"
)

var reWildcard = regexp.MustCompile(`\{[^}]+\}`)

// fill gives a route pattern's wildcards a value. The guards run before
// a handler reads them, so for the refused roles any value will do; for
// the administrator a missing record is a 404, which is still "let in".
func fill(pattern string, f fx) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.TrimSuffix(path, "{$}")
	vals := map[string]string{"{id}": strconv.FormatInt(f.ss[0].ID, 10), "{team}": "A", "{key}": "2027-01-03-morning",
		"{year}": "2027", "{service}": strconv.FormatInt(f.ss[0].ID, 10), "{date}": "2027-01-03", "{code}": "L1",
		"{person}": "staff:1", "{token}": strings.Repeat("A", 43)}
	path = reWildcard.ReplaceAllStringFunc(path, func(w string) string {
		if v, ok := vals[w]; ok {
			return v
		}
		return "1"
	})
	return method, path
}

// ACC-1: every route against every role. Admin routes let in only a
// signed-in administrator past the app step; everyone else is sent to
// sign in, sent to the app step, or refused. Day-of view routes let in
// the service's lead and administrators, and viewers to look. A route added without a
// guard fails here, because every registered route is tried.
func TestRouteTable(t *testing.T) {
	f := newFx(t)
	s := &web.Server{TOTP: testTOTP, DB: f.d, Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()
	routes := web.Routes(s)
	f.d.Exec(`DELETE FROM sessions`)

	var admins int
	for pattern, kind := range routes {
		_, path, _ := strings.Cut(pattern, " ")
		if strings.HasPrefix(path, "/admin") != (kind == "admin") || strings.HasPrefix(path, "/day/") != (kind == "day") ||
			(path == "/lineup" || strings.HasPrefix(path, "/lineup/")) != (kind == "lineup") ||
			strings.HasPrefix(path, "/sns/") != (kind == "provider") {
			t.Errorf("%s is %s", pattern, kind)
		}
		if kind == "admin" {
			admins++
		}
		// Posted by an outside service: POST only, never opened (ACC-5).
		if kind == "provider" && !strings.HasPrefix(pattern, "POST ") {
			t.Errorf("%s: a provider route must be POST only", pattern)
		}
	}
	if admins < 60 {
		t.Fatalf("only %d admin routes registered", admins)
	}

	f.d.Exec(`UPDATE officers SET active = 0 WHERE name = 'Elder Dawson'`)
	// The lineup pages show published services only.
	f.d.Exec(`UPDATE services SET status = 'published'`)
	// The day-of view's lead: the service's own, so the seed's default
	// lead (Elder Able, the "elder" below) doesn't lead it.
	f.d.Exec(`UPDATE services SET day_of_lead_id = (SELECT id FROM officers WHERE name = 'Elder Bishop') WHERE id = ?`, f.ss[0].ID)
	type who struct {
		name, kind, person string
		mfa                bool
		cookie             string
	}
	whos := []who{
		{name: "anonymous"},
		{"elder (RE)", "officer", "Elder Able", false, ""},
		{"lead", "officer", "Elder Bishop", false, ""},
		{"deacon", "officer", "Deacon Zeller", false, ""},
		{"pastor (TE)", "officer", "Pastor Allen", false, ""},
		{"viewer", "staff", "Assistant Ford", false, ""},
		{"admin, no app code", "staff", "Admin Avery", false, ""},
		{"admin", "staff", "Admin Avery", true, ""},
		{"packet mailbox", "staff", "Fallback Mailbox", false, ""},
		{"deactivated", "officer", "Elder Dawson", false, ""},
	}
	req := func(w who, method, path string) *httptest.ResponseRecorder {
		var r *http.Request
		if method == "POST" {
			form := url.Values{}
			if w.cookie != "" {
				form.Set("csrf", auth.CSRF(w.cookie))
			}
			r = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		if w.cookie != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: w.cookie})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	// toSignIn: the guard sent him to sign in (not a page's own redirect
	// to /signin?done=…, as signing out does).
	toSignIn := func(rec *httptest.ResponseRecorder) bool {
		loc := rec.Header().Get("Location")
		return rec.Code == http.StatusSeeOther && (loc == "/signin" || strings.HasPrefix(loc, "/signin?next="))
	}

	for pattern, kind := range routes {
		method, path := fill(pattern, f)
		for _, w := range whos {
			if w.person != "" { // a session of his own for each request: some routes sign out
				w.cookie = sessionFor(t, f.d, w.kind, w.person, now, w.mfa)
			}
			if kind == "admin" && method == "POST" && w.name == "admin" {
				continue // the administrator's POSTs are the screens' own tests
			}
			rec := req(w, method, path)
			loc := rec.Header().Get("Location")
			var ok bool
			switch {
			case kind == "public":
				ok = rec.Code < 500
			// Signed posts only: a session or form token gets nobody in
			// (bounce reports are off here, so 404; unsigned is 400).
			case kind == "provider":
				ok = rec.Code == http.StatusNotFound || rec.Code == http.StatusBadRequest
			case w.name == "anonymous", w.name == "packet mailbox", w.name == "deactivated":
				ok = toSignIn(rec)
			case kind == "signed-in":
				ok = rec.Code < 500 && !toSignIn(rec)
			// The day-of view: the service's lead and administrators act,
			// viewers look, other officers are refused (DAY-2, ACC-7).
			case kind == "day" && w.name == "admin, no app code":
				ok = rec.Code == http.StatusSeeOther && strings.HasPrefix(loc, "/signin/enrol")
			case kind == "day" && (w.name == "lead" || w.name == "admin" || (w.name == "viewer" && method == "GET")):
				ok = rec.Code != http.StatusForbidden && !toSignIn(rec) && rec.Code < 500
			case kind == "day":
				ok = rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "day-of lead")
			// The lineup pages: everyone who may view lineups gets past the
			// guard (a morning service here); only officers act, so a viewer's
			// or staff administrator's standby POST is refused as not an
			// officer.
			case kind == "lineup" && method == "POST" && strings.HasSuffix(path, "/standby") && (w.name == "viewer" || strings.HasPrefix(w.name, "admin")):
				ok = rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "Only officers")
			case kind == "lineup":
				ok = rec.Code < 500 && !toSignIn(rec) && !strings.Contains(rec.Body.String(), "lineup is closed to you") &&
					!strings.Contains(rec.Body.String(), "lineups are only for")
			case w.name == "admin, no app code":
				ok = rec.Code == http.StatusSeeOther && strings.HasPrefix(loc, "/signin/enrol")
			case w.name == "admin":
				ok = rec.Code != http.StatusForbidden && !toSignIn(rec) && rec.Code < 500
			default: // officers and viewers on admin routes
				ok = rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "for administrators")
			}
			if !ok {
				t.Errorf("%s as %s: %d %s", pattern, w.name, rec.Code, loc)
			}
		}
	}
}
