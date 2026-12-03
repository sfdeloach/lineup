package web_test

import (
	"context"
	"encoding/base32"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/totp"
)

// browse is one browser: it keeps the session cookie it is given.
type browse struct {
	f      fx
	cookie string
	remote string
}

func (f fx) browser() *browse { return &browse{f: f, remote: "192.0.2.20:50000"} }

// req makes a request as this browser and keeps any new session cookie.
func (b *browse) req(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if form != nil {
		if b.cookie != "" && form.Get("csrf") == "" {
			form = cloneValues(form)
			form.Set("csrf", auth.CSRF(b.cookie))
		}
		r = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.RemoteAddr = b.remote
	if b.cookie != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.cookie})
	}
	w := httptest.NewRecorder()
	b.f.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			b.cookie = c.Value
			if c.MaxAge < 0 {
				b.cookie = ""
			}
		}
	}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") && (w.Code < 300 || w.Code >= 400) && w.Code < 500 {
		checkA11y(t, method+" "+path, w.Body.String())
	}
	return w
}

var tokRE = regexp.MustCompile(`/signin/([A-Za-z0-9_-]{43})`)

// sendLinks sends every queued sign-in email, as the outbox would at
// the fixture's time, and returns the link tokens by address.
func (f fx) sendLinks(t *testing.T) map[string]string {
	t.Helper()
	ctx := context.Background()
	items, err := outbox.List(ctx, f.d)
	if err != nil {
		t.Fatal(err)
	}
	c := notice.Composer{BaseURL: "http://127.0.0.1:8080", Now: func() time.Time { return now }}
	out := map[string]string{}
	for _, it := range items {
		if it.Kind != notice.KindSignIn || it.Status != outbox.Queued {
			continue
		}
		tx, _ := f.d.Begin()
		m, err := c.Render(ctx, tx, it)
		if err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		tx.ExecContext(ctx, `UPDATE outbox SET status = 'sent' WHERE id = ?`, it.ID)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		out[m.To.Address] = tokRE.FindStringSubmatch(m.Text)[1]
	}
	return out
}

// signInAs signs a browser in by link for an address, returning where
// the button sent it.
func (b *browse) signInAs(t *testing.T, email, next string) string {
	t.Helper()
	form := url.Values{"email": {email}}
	if next != "" {
		form.Set("next", next)
	}
	if w := b.req(t, "POST", "/signin", form); w.Code != http.StatusOK {
		t.Fatalf("ask: %d", w.Code)
	}
	tok := b.f.sendLinks(t)[email]
	if tok == "" {
		t.Fatalf("no link sent to %s", email)
	}
	w := b.req(t, "POST", "/signin/"+tok, url.Values{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("use link: %d", w.Code)
	}
	return w.Header().Get("Location")
}

func signInItems(t *testing.T, f fx) int {
	t.Helper()
	var n int
	f.d.QueryRow(`SELECT count(*) FROM outbox WHERE kind = 'sign-in'`).Scan(&n)
	return n
}

// ACC-4: asking for a link says the same thing whoever the address
// belongs to, and sends only to someone who may sign in.
func TestSignInRequest(t *testing.T) {
	f := newFx(t)
	b := f.browser()
	if w := b.req(t, "GET", "/signin?next=/me", nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `name="next" value="/me"`) {
		t.Fatalf("GET /signin: %d", w.Code)
	}
	var bodies []string
	for _, email := range []string{"elder.able@example.org", "nobody@example.org", "fallback.packet@example.org"} {
		w := b.req(t, "POST", "/signin", url.Values{"email": {email}})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", email, w.Code)
		}
		bodies = append(bodies, strings.ReplaceAll(w.Body.String(), email, "ADDRESS"))
	}
	if bodies[0] != bodies[1] || bodies[0] != bodies[2] {
		t.Error("the answer differs by address")
	}
	want(t, bodies[0], "Check your email", "works once, for 15 minutes")
	if n := signInItems(t, f); n != 1 {
		t.Errorf("%d sign-in emails queued, want 1 (Elder Able only)", n)
	}

	w := b.req(t, "POST", "/signin", url.Values{"email": {"not an address"}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Enter your email address") {
		t.Errorf("bad address: %d", w.Code)
	}
	// Per IP: 10 requests in 15 minutes (the bad one above counted).
	for i := 0; i < 6; i++ {
		b.req(t, "POST", "/signin", url.Values{"email": {"nobody@example.org"}})
	}
	w = b.req(t, "POST", "/signin", url.Values{"email": {"elder.archer@example.org"}})
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "Wait 15 minutes") {
		t.Errorf("11th request: %d", w.Code)
	}
	if n := signInItems(t, f); n != 1 {
		t.Errorf("a refused request queued an email: %d", n)
	}
	// Another address isn't limited by this one.
	c := f.browser()
	c.remote = "198.51.100.7:40000"
	if w := c.req(t, "POST", "/signin", url.Values{"email": {"elder.archer@example.org"}}); w.Code != http.StatusOK {
		t.Errorf("another IP: %d", w.Code)
	}
}

// ACC-4, ACC-5, ACC-9: opening a link changes nothing; the button signs
// in once; used, expired and unknown links are explained.
func TestSignInLink(t *testing.T) {
	f := newFx(t)
	b := f.browser()
	b.req(t, "POST", "/signin", url.Values{"email": {"elder.able@example.org"}, "next": {"https://evil.example/x"}})
	b.req(t, "POST", "/signin", url.Values{"email": {"assistant.ford@example.org"}, "next": {"/me?x=1"}})
	toks := f.sendLinks(t)
	able, ford := toks["elder.able@example.org"], toks["assistant.ford@example.org"]

	for range 2 {
		w := b.req(t, "GET", "/signin/"+able, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("open: %d", w.Code)
		}
		want(t, w.Body.String(), "Sign in as Elder Able", `action="/signin/`+able+`"`)
		if len(w.Result().Cookies()) != 0 {
			t.Error("opening the link set a cookie")
		}
	}
	var n int
	f.d.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n)
	f.d.QueryRow(`SELECT count(*) FROM sign_in_links WHERE used_at IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Error("opening the link used it")
	}

	w := b.req(t, "POST", "/signin/"+able, url.Values{})
	wantRedirect(t, w.Code, w.Header(), "/") // the outside next was dropped
	c := w.Result().Cookies()[0]
	if c.Name != sessionCookie || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure ||
		!c.Expires.Equal(now.Add(auth.Max).Truncate(time.Second)) {
		t.Errorf("cookie %+v", c)
	}
	w = b.req(t, "GET", "/", nil)
	wantRedirect(t, w.Code, w.Header(), "/me")

	// The same link again, in another browser: refused, nothing changes.
	other := f.browser()
	w = other.req(t, "POST", "/signin/"+able, url.Values{})
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "has been used") || other.cookie != "" {
		t.Errorf("reused: %d", w.Code)
	}
	if w := other.req(t, "GET", "/signin/"+able, nil); w.Code != http.StatusGone {
		t.Errorf("open a used link: %d", w.Code)
	}
	if w := other.req(t, "GET", "/signin/"+strings.Repeat("A", 43), nil); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), "link doesn&#39;t work") {
		t.Errorf("unknown link: %d", w.Code)
	}
	// Expired: 15 minutes after sending.
	f.d.Exec(`UPDATE sign_in_links SET expires_at = '2026-12-24T14:59:59Z' WHERE used_at IS NULL`)
	if w := other.req(t, "POST", "/signin/"+ford, url.Values{}); w.Code != http.StatusGone ||
		!strings.Contains(w.Body.String(), "has run out") || other.cookie != "" {
		t.Errorf("expired: %d", w.Code)
	}
}

// ACC-4: a man deactivated after his link was sent can't use it, and
// the packet mailbox's session (if one were ever made) is refused.
func TestSignInRefused(t *testing.T) {
	f := newFx(t)
	b := f.browser()
	b.req(t, "POST", "/signin", url.Values{"email": {"elder.archer@example.org"}})
	tok := f.sendLinks(t)["elder.archer@example.org"]
	f.d.Exec(`UPDATE officers SET active = 0 WHERE name = 'Elder Archer'`)
	if w := b.req(t, "GET", "/signin/"+tok, nil); w.Code != http.StatusNotFound {
		t.Errorf("open, deactivated: %d", w.Code)
	}
	if w := b.req(t, "POST", "/signin/"+tok, url.Values{}); w.Code != http.StatusNotFound || b.cookie != "" {
		t.Errorf("use, deactivated: %d", w.Code)
	}

	packet := &browse{f: f, cookie: sessionFor(t, f.d, "staff", "Fallback Mailbox", now, false)}
	w := packet.req(t, "GET", "/me", nil)
	wantRedirect(t, w.Code, w.Header(), "/signin?next=%2Fme")
	if packet.cookie != "" {
		t.Error("the packet mailbox's cookie wasn't cleared")
	}
}

// ACC-6: an administrator's first sign-in sets up his app; later ones
// ask for its code, or a recovery code; five wrong codes sign him out.
func TestAdminSignIn(t *testing.T) {
	f := newFx(t)
	f.d.Exec(`DELETE FROM sessions`)
	b := f.browser()
	loc := b.signInAs(t, "admin.avery@example.org", "/admin/roles")
	if loc != "/signin/enrol?next=%2Fadmin%2Froles" {
		t.Fatalf("first sign-in went to %q", loc)
	}
	// Not past the app step: admin pages send him to it.
	w := b.req(t, "GET", "/admin/officers", nil)
	wantRedirect(t, w.Code, w.Header(), "/signin/enrol?next=%2Fadmin%2Fofficers")

	w = b.req(t, "GET", loc, nil)
	m := regexp.MustCompile(`<code>([A-Z2-7 ]+)</code>`).FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("enrol page: %d", w.Code)
	}
	want(t, w.Body.String(), "otpauth://totp/Lineup:Admin%20Avery?", "Set up your authenticator app")
	secret, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(m[1], " ", ""))

	w = b.req(t, "POST", "/signin/enrol", url.Values{"code": {"000000"}, "next": {"/admin/roles"}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "That code isn&#39;t right") {
		t.Errorf("wrong code: %d", w.Code)
	}
	before := b.cookie
	w = b.req(t, "POST", "/signin/enrol", url.Values{"code": {totp.Code(secret, now)}, "next": {"/admin/roles"}})
	if w.Code != http.StatusOK || b.cookie == before {
		t.Fatalf("enrol: %d, cookie rotated %v", w.Code, b.cookie != before)
	}
	codes := regexp.MustCompile(`<li><code>([a-z2-9]{5}-[a-z2-9]{5})</code></li>`).FindAllStringSubmatch(w.Body.String(), -1)
	if len(codes) != 10 || !strings.Contains(w.Body.String(), `href="/admin/roles"`) {
		t.Fatalf("codes page: %d codes", len(codes))
	}
	if w := b.req(t, "GET", "/admin/roles", nil); w.Code != http.StatusOK {
		t.Errorf("admin after enrolling: %d", w.Code)
	}

	// Next sign-in: the code prompt. Five wrong codes end the session.
	c := f.browser()
	if loc := c.signInAs(t, "admin.avery@example.org", ""); loc != "/signin/code" {
		t.Fatalf("second sign-in went to %q", loc)
	}
	for i := 1; i <= auth.MaxFailures; i++ {
		w = c.req(t, "POST", "/signin/code", url.Values{"code": {"000000"}})
		if i < auth.MaxFailures && w.Code != http.StatusUnprocessableEntity {
			t.Errorf("wrong code %d: %d", i, w.Code)
		}
	}
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Too many wrong codes") || c.cookie != "" {
		t.Errorf("fifth wrong code: %d, cookie %q", w.Code, c.cookie)
	}

	// A recovery code works once, and he is emailed.
	d := f.browser()
	d.signInAs(t, "admin.avery@example.org", "")
	w = d.req(t, "POST", "/signin/recovery", url.Values{"code": {strings.ToUpper(codes[0][1])}})
	wantRedirect(t, w.Code, w.Header(), "/admin")
	var mailed int
	f.d.QueryRow(`SELECT count(*) FROM outbox WHERE kind = 'recovery-used'`).Scan(&mailed)
	if mailed != 1 {
		t.Errorf("%d recovery-used emails", mailed)
	}
	f.d.Exec(`DELETE FROM sign_in_links`) // three links in 15 minutes is the limit; time has passed
	e := f.browser()
	e.signInAs(t, "admin.avery@example.org", "")
	if w := e.req(t, "POST", "/signin/recovery", url.Values{"code": {codes[0][1]}}); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("recovery code reused: %d", w.Code)
	}
	// An app code works (a later step than the one used to enrol).
	w = e.req(t, "POST", "/signin/code", url.Values{"code": {totp.Code(secret, now.Add(totp.Period))}})
	if w.Code != http.StatusSeeOther {
		t.Errorf("app code: %d", w.Code)
	}
}

// ACC-9: signing out ends this session; signing out everywhere ends all.
func TestSignOut(t *testing.T) {
	f := newFx(t)
	b, c := f.browser(), f.browser()
	b.signInAs(t, "elder.able@example.org", "")
	c.cookie = sessionFor(t, f.d, "officer", "Elder Able", now, false)

	if w := b.req(t, "POST", "/signout", url.Values{"csrf": {"forged"}}); w.Code != http.StatusForbidden {
		t.Errorf("sign out without the form token: %d", w.Code)
	}
	w := b.req(t, "POST", "/signout", url.Values{})
	wantRedirect(t, w.Code, w.Header(), "/signin?done=signed-out")
	if b.cookie != "" {
		t.Error("cookie not cleared")
	}
	if w := c.req(t, "GET", "/me", nil); w.Code != http.StatusOK {
		t.Errorf("his other session ended too: %d", w.Code)
	}
	b.signInAs(t, "elder.able@example.org", "")
	w = b.req(t, "POST", "/signout/all", url.Values{})
	wantRedirect(t, w.Code, w.Header(), "/signin?done=signed-out-all")
	if w := c.req(t, "GET", "/me", nil); w.Code != http.StatusSeeOther {
		t.Errorf("after sign out everywhere: %d", w.Code)
	}
	if w := b.req(t, "GET", "/signin?done=signed-out-all", nil); !strings.Contains(w.Body.String(), "signed out on every device") {
		t.Error("no signed-out message")
	}
}
