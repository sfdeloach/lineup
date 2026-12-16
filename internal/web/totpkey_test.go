package web_test

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/logging"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
	"github.com/sfdeloach/lineup/internal/web"
)

// withKey is the fixture served with another TOTP key (nil: none), and
// a log to read.
func (f fx) withKey(box *totp.Box) (fx, *bytes.Buffer) {
	var logs bytes.Buffer
	s := &web.Server{TOTP: box, DB: f.d, Now: func() time.Time { return now }, Log: logging.New(&logs)}
	f.h = s.Handler()
	return f, &logs
}

func checkKeyLog(t *testing.T, logs *bytes.Buffer, who person.Ref) {
	t.Helper()
	l := logs.String()
	if !strings.Contains(l, "level=ERROR") || !strings.Contains(l, "who="+who.String()) ||
		!strings.Contains(l, "TOTP key") {
		t.Errorf("log lacks the error naming %s:\n%s", who, l)
	}
	if strings.Contains(l, "@") || strings.Contains(l, "Avery") {
		t.Errorf("log names the person:\n%s", l)
	}
}

// ACC-6: with a TOTP key that didn't seal his app, an administrator is
// told what to do before typing a code, and a right code never lets him
// through. His recovery codes still work.
func TestAppStepWrongKey(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.d.Exec(`DELETE FROM sessions`)
	var id int64
	f.d.QueryRow(`SELECT id FROM staff WHERE name = 'Admin Avery'`).Scan(&id)
	avery := person.StaffRef(id)
	secret, err := auth.StartEnrol(ctx, f.d, testTOTP, avery, now)
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := f.d.Begin()
	codes, ok, err := auth.ConfirmEnrol(ctx, tx, testTOTP, avery, totp.Code(secret, now), now)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	tx.Commit()

	g, logs := f.withKey(totp.NewBox(keyfile.Key{9}))
	b := g.browser()
	if loc := b.signInAs(t, "admin.avery@example.org", ""); loc != "/signin/code" {
		t.Fatalf("sign-in went to %q", loc)
	}
	w := b.req(t, "GET", "/signin/code", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code page: %d", w.Code)
	}
	want(t, w.Body.String(), "can&#39;t check your authenticator app", "lineup totp reset", `href="/signin/recovery"`)

	later := now.Add(totp.Period)
	w = b.req(t, "POST", "/signin/code", url.Values{"code": {totp.Code(secret, later)}})
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("right code, wrong key: %d", w.Code)
	}
	w = b.req(t, "GET", "/admin/roles", nil)
	wantRedirect(t, w.Code, w.Header(), "/signin/code?next=%2Fadmin%2Froles")
	var failures int
	f.d.QueryRow(`SELECT max(failures) FROM sessions`).Scan(&failures)
	if failures != 0 {
		t.Errorf("a wrong key counted as %d wrong codes", failures)
	}
	checkKeyLog(t, logs, avery)

	// Recovery codes don't depend on the key.
	w = b.req(t, "POST", "/signin/recovery", url.Values{"code": {codes[0]}})
	wantRedirect(t, w.Code, w.Header(), "/admin")
}

// ACC-6: with no TOTP key, an administrator can't set up an app: his
// sign-in link says so and leaves him signed out, and the link still
// works once a key is in place.
func TestAppStepNoKey(t *testing.T) {
	f := newFx(t)
	f.d.Exec(`DELETE FROM sessions`)
	var id int64
	f.d.QueryRow(`SELECT id FROM staff WHERE name = 'Admin Avery'`).Scan(&id)
	avery := person.StaffRef(id)

	g, logs := f.withKey(nil)
	b := g.browser()
	if w := b.req(t, "POST", "/signin", url.Values{"email": {"admin.avery@example.org"}}); w.Code != http.StatusOK {
		t.Fatalf("ask: %d", w.Code)
	}
	tok := f.sendLinks(t)["admin.avery@example.org"]
	w := b.req(t, "POST", "/signin/"+tok, url.Values{})
	if w.Code != http.StatusServiceUnavailable || b.cookie != "" {
		t.Fatalf("use link with no key: %d, cookie %q", w.Code, b.cookie)
	}
	want(t, w.Body.String(), "can&#39;t check authenticator apps on this server")
	if strings.Contains(w.Body.String(), "recovery code") {
		t.Error("offered recovery codes he doesn't have")
	}
	var apps int
	f.d.QueryRow(`SELECT count(*) FROM totp`).Scan(&apps)
	if apps != 0 {
		t.Errorf("%d apps started with no key", apps)
	}
	checkKeyLog(t, logs, avery)

	// A session that somehow reached the enrol page gets the same answer.
	c := g.browser()
	c.cookie = sessionFor(t, f.d, "staff", "Admin Avery", now, false)
	if w := c.req(t, "GET", "/signin/enrol", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("enrol page with no key: %d", w.Code)
	}
	if w := c.req(t, "POST", "/signin/enrol/start", url.Values{}); w.Code != http.StatusServiceUnavailable {
		t.Errorf("enrol start with no key: %d", w.Code)
	}

	// The link wasn't used up: with the key, it signs him in to set up.
	b2 := f.browser()
	w = b2.req(t, "POST", "/signin/"+tok, url.Values{})
	wantRedirect(t, w.Code, w.Header(), "/signin/enrol")
}
