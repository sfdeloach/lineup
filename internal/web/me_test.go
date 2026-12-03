package web_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var reEmail = regexp.MustCompile(`[a-z.]+@example\.org`)

// CRC-11, ACC-10, ACC-7: an officer's page lists his upcoming positions
// in published lineups and his own contact details, and no one else's.
func TestMyPage(t *testing.T) {
	f := newFx(t)
	able := &browse{f: f, cookie: sessionFor(t, f.d, "officer", "Elder Able", now, false)}

	w := able.req(t, "GET", "/me", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/me: %d", w.Code)
	}
	want(t, w.Body.String(), "Signed in as <strong>Elder Able</strong>", "no upcoming positions",
		"elder.able@example.org", "(407) 555-0101", "Sign out on every device")

	f.publish(t)
	body := able.req(t, "GET", "/me", nil).Body.String()
	want(t, body, "Sun Jan 3, 2027, 9:30 am", "Sun Jan 3, 2027, 11:00 am", "(L1)", "Not yet confirmed",
		`href="/guide/L1"`)
	if n := strings.Count(body, `href="/guide/L1"`); n != 2 {
		t.Errorf("%d positions listed, want 2", n)
	}
	for _, e := range reEmail.FindAllString(body, -1) {
		if e != "elder.able@example.org" {
			t.Errorf("another person's email on his page: %s", e)
		}
	}
	if strings.Count(body, "555-") != 1 {
		t.Error("a phone number other than his own")
	}
	if strings.Contains(body, "authenticator") {
		t.Error("an officer sees the app section")
	}

	// A viewer: name, email, signing out; no positions, no mobile.
	ford := &browse{f: f, cookie: sessionFor(t, f.d, "staff", "Assistant Ford", now, false)}
	body = ford.req(t, "GET", "/me", nil).Body.String()
	want(t, body, "Assistant Ford", "assistant.ford@example.org")
	if strings.Contains(body, "upcoming positions") || strings.Contains(body, "Mobile") {
		t.Error("a viewer's page shows officer sections")
	}
	// Neither may open an admin page.
	for _, b := range []*browse{able, ford} {
		if w := b.req(t, "GET", "/admin", nil); w.Code != http.StatusForbidden {
			t.Errorf("/admin: %d", w.Code)
		}
	}

	// An administrator past the app step sees his recovery codes left.
	avery := &browse{f: f, cookie: f.cookie}
	body = avery.req(t, "GET", "/me", nil).Body.String()
	want(t, body, "Your authenticator app", "Not set up yet", `href="/admin">Administration</a>`)
}
