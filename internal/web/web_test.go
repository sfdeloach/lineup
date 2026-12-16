package web_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/totp"
	"github.com/sfdeloach/lineup/internal/web"
)

var now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

type fx struct {
	d      *sql.DB
	h      http.Handler
	ss     []lineup.Service
	cookie string // Admin Avery's session, past the app step, for admin pages
}

func newFx(t *testing.T) fx {
	t.Helper()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	s := &web.Server{TOTP: testTOTP, DB: d, Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return fx{d, s.Handler(), ss, adminSession(t, d, now)}
}

// adminRef is Admin Avery's actor string, as the audit log records it.
func (f fx) adminRef(t *testing.T) string {
	t.Helper()
	var id int64
	if err := f.d.QueryRow(`SELECT id FROM staff WHERE name = 'Admin Avery'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return person.StaffRef(id).String()
}

// testTOTP seals authenticator secrets in tests, with a fixed key.
var testTOTP = totp.NewBox(keyfile.Key{7})

// sessionCookie is the session cookie's name over http, as in tests.
const sessionCookie = "lineup_session"

// adminSession signs Admin Avery in as of at, past the authenticator-
// app step, and returns his session ID for the cookie.
func adminSession(t *testing.T, d *sql.DB, at time.Time) string {
	t.Helper()
	return sessionFor(t, d, "staff", "Admin Avery", at, true)
}

// sessionFor signs someone in (an officer or staff, by name) as of at,
// with or without the app step, and returns the session ID.
func sessionFor(t *testing.T, d *sql.DB, kind, name string, at time.Time, mfa bool) string {
	t.Helper()
	ctx := context.Background()
	table := map[string]string{"staff": "staff", "officer": "officers"}[kind]
	var id int64
	if err := d.QueryRow(`SELECT id FROM `+table+` WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatalf("%s %s: %v", kind, name, err)
	}
	ref := person.StaffRef(id)
	if kind == "officer" {
		ref = person.OfficerRef(id)
	}
	raw, sess, err := auth.Start(ctx, d, ref, at)
	if err != nil {
		t.Fatal(err)
	}
	if mfa {
		if raw, _, err = auth.PassMFA(ctx, d, sess, at); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}

func (f fx) at(t *testing.T, svc int, code string) lineup.Assignment {
	t.Helper()
	as, _ := lineup.Assignments(context.Background(), f.d, f.ss[svc].ID)
	for _, a := range as {
		if a.Position.Code == code {
			return a
		}
	}
	t.Fatalf("no %s", code)
	return lineup.Assignment{}
}

func (f fx) link(t *testing.T, a lineup.Assignment, action string, expires time.Time) string {
	t.Helper()
	s, err := token.New(context.Background(), f.d, a.ID, a.OfficerID, action, expires)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fx) state(t *testing.T, a lineup.Assignment) lineup.Assignment {
	t.Helper()
	got, _ := lineup.GetAssignment(context.Background(), f.d, a.ID)
	return got
}

func (f fx) do(t *testing.T, method, path, remote string) (int, http.Header, string) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	if remote != "" {
		r.RemoteAddr = remote
	}
	if f.cookie != "" && strings.HasPrefix(path, "/admin") {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.cookie})
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Code, w.Header(), w.Body.String()
}

func want(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("page missing %q", p)
		}
	}
}

var later = now.Add(240 * time.Hour)

// ACC-5: opening a link (GET or HEAD) shows a page with one button and
// changes nothing; the token stays unused.
func TestOpeningLinkChangesNothing(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L1")
	tok := f.link(t, a, token.Confirm, later)

	for _, method := range []string{"GET", "GET", "HEAD"} {
		code, h, body := f.do(t, method, "/a/"+tok, "")
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", method, code)
		}
		if h.Get("Referrer-Policy") != "no-referrer" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", method, h)
		}
		if method == "GET" {
			want(t, body, "Elder Able", "Lakeside 1 (L1)", "1 bread, 2 wine", "Sunday, January 3, 2027, 9:30 am",
				`<form method="post" action="/a/`+tok+`">`, "Confirm: I will serve", "Nothing has changed yet")
		}
	}
	if got := f.state(t, a); got.State != lineup.Assigned {
		t.Errorf("state %s after opening link, want assigned", got.State)
	}
	if _, err := token.Lookup(context.Background(), f.d, tok, now); err != nil {
		t.Errorf("token after opening: %v, want unused", err)
	}
}

// CRC-2, ACC-5: the second tap (POST) confirms; repeating it says
// "already done".
func TestConfirmByPost(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L1")
	tok := f.link(t, a, token.Confirm, later)

	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	want(t, body, "Thank you, you&#39;re confirmed", "Lakeside 1")
	if got := f.state(t, a); got.State != lineup.Confirmed {
		t.Errorf("state %s, want confirmed", got.State)
	}

	for _, method := range []string{"POST", "GET"} {
		code, _, body = f.do(t, method, "/a/"+tok, "")
		if code != http.StatusOK {
			t.Errorf("%s again: status %d", method, code)
		}
		want(t, body, "Already done", "already confirmed")
	}
}

// ACC-5: releasing by POST opens the position, queues the confirmation
// email, and switches off the confirm link.
func TestReleaseByPost(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "W7")
	confirm := f.link(t, a, token.Confirm, later)
	release := f.link(t, a, token.Release, later)

	_, _, body := f.do(t, "GET", "/a/"+release, "")
	want(t, body, "Release my position", "Wayside 7 (W7)")

	code, _, body := f.do(t, "POST", "/a/"+release, "")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, body, "Position released", "A confirmation email is on its way")
	if got := f.state(t, a); got.State != lineup.Open || got.OfficerID != 0 {
		t.Errorf("after release: %+v", got)
	}
	its, _ := outbox.List(context.Background(), f.d)
	if len(its) != 1 || its[0].Kind != "released" {
		t.Errorf("outbox %+v, want one release confirmation", its)
	}

	_, _, body = f.do(t, "POST", "/a/"+release, "")
	want(t, body, "already released")

	code, _, body = f.do(t, "POST", "/a/"+confirm, "")
	if code != http.StatusConflict {
		t.Errorf("confirm after release: status %d, want 409", code)
	}
	want(t, body, "no longer applies")
}

// ACC-5: a link acts only on its own assignment.
func TestLinkActsOnlyOnItsAssignment(t *testing.T) {
	f := newFx(t)
	first, second := f.at(t, 0, "L2"), f.at(t, 1, "L2")
	f.do(t, "POST", "/a/"+f.link(t, first, token.Release, later), "")
	if got := f.state(t, second); got.State != lineup.Assigned || got.OfficerID != second.OfficerID {
		t.Errorf("2nd service changed: %+v", got)
	}
}

func TestBadLinks(t *testing.T) {
	f := newFx(t)
	for _, method := range []string{"GET", "POST"} {
		code, _, body := f.do(t, method, "/a/AAAAAAAAAAAAAAAAAAAAAA", "")
		if code != http.StatusNotFound {
			t.Errorf("%s unknown token: status %d, want 404", method, code)
		}
		want(t, body, "Link not recognized")
	}
	a := f.at(t, 0, "L3")
	expired := f.link(t, a, token.Confirm, now)
	for _, method := range []string{"GET", "POST"} {
		code, _, body := f.do(t, method, "/a/"+expired, "")
		if code != http.StatusGone {
			t.Errorf("%s expired: status %d, want 410", method, code)
		}
		want(t, body, "expired")
	}
	if got := f.state(t, a); got.State != lineup.Assigned {
		t.Errorf("expired link changed state to %s", got.State)
	}
	if code, _, _ := f.do(t, "DELETE", "/a/"+expired, ""); code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: status %d, want 405", code)
	}
}

// GEN-9: a guide shows the trays, the shared part, then the position's
// own part; the standby guide has no position.
func TestGuide(t *testing.T) {
	f := newFx(t)
	code, _, body := f.do(t, "GET", "/guide/W9", "")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, body, "Wayside 9", "2 bread, 2 wine", "positions 1 to 9 (the stack)", "<ol>",
		"Line up at the back", "sections marked 9")
	checkA11y(t, "/guide/W9", body)

	_, _, body = f.do(t, "GET", "/guide/LT", "")
	want(t, body, "Lakeside transept", "Evening service", "pastor in the pulpit")
	if strings.Contains(body, "bread") {
		t.Error("evening guide shows trays")
	}
	checkA11y(t, "/guide/LT", body)

	_, _, body = f.do(t, "GET", "/guide/L10", "")
	want(t, body, "cry rooms", "audio and sound booths", "<ul>")

	code, _, body = f.do(t, "GET", "/guide/standby", "")
	if code != http.StatusOK {
		t.Fatalf("standby: status %d", code)
	}
	want(t, body, "Guide for standing by", "Thank you for standing by")
	checkA11y(t, "/guide/standby", body)

	if code, _, _ := f.do(t, "GET", "/guide/X99", ""); code != http.StatusNotFound {
		t.Errorf("unknown position: status %d", code)
	}
}

func TestStatic(t *testing.T) {
	f := newFx(t)
	code, h, body := f.do(t, "GET", "/static/app.css", "")
	if code != http.StatusOK || !strings.Contains(h.Get("Content-Type"), "text/css") || !strings.Contains(body, ".button") {
		t.Errorf("app.css: %d %s", code, h.Get("Content-Type"))
	}
}

// GEN-7: the administrator page shows each position's ID, man, status
// and trays. Local only.
func TestAdminPage(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L1")
	f.do(t, "POST", "/a/"+f.link(t, a, token.Confirm, later), "")

	code, _, body := f.do(t, "GET", "/admin", "127.0.0.1:50000")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if n := strings.Count(body, `<tr class="state-`); n != 40 {
		t.Errorf("%d position rows, want 40", n)
	}
	want(t, body,
		"Sunday, January 3, 2027, 9:30 am · 1st service", "Sunday, January 3, 2027, 11:00 am · 2nd service",
		"1 confirmed, 19 unconfirmed, 0 open", "0 confirmed, 19 unconfirmed, 1 open",
		`<tr class="state-confirmed">`, "<td>L1</td>", "<td>Elder Able</td>", "Confirmed",
		`<tr class="state-open">`, "<td>W10</td>", "1B / 2W", "2B / 2W")

	if code, _, _ := f.do(t, "GET", "/admin", "192.0.2.10:50000"); code != http.StatusOK {
		t.Errorf("from another machine: status %d", code)
	}
	if code, _, _ := (fx{d: f.d, h: f.h}).do(t, "GET", "/admin", "192.0.2.10:50000"); code != http.StatusSeeOther {
		t.Errorf("not signed in: status %d, want 303", code)
	}
}

// NFR-9, NFR-10, REC-1: the administrator page shows open alerts, a
// paused banner with the held count, frozen lineups and the next job.
func TestAdminPageSchedulerState(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	code, _, body := f.do(t, "GET", "/admin", "127.0.0.1:50000")
	if code != http.StatusOK || strings.Contains(body, "Messages are paused") || strings.Contains(body, "open alert") {
		t.Fatalf("quiet page: %d", code)
	}
	if err := scheduler.Plan(ctx, f.d, now); err != nil {
		t.Fatal(err)
	}
	alert.Raise(ctx, f.d, "k", alert.JobLate, "Sun Jan 3, 2027, morning service 1: the publish ran 3 hours late.", now)
	settings.SetPaused(ctx, f.d, true, "cli")
	outbox.Enqueue(ctx, f.d, outbox.Item{SendKey: "x", Kind: "test", To: person.StaffRef(1)}, now)
	f.d.Exec(`UPDATE services SET status = 'published', frozen_at = '2027-01-01T22:00:00Z' WHERE id = ?`, f.ss[0].ID)
	f.d.Exec(`UPDATE jobs SET status = 'done' WHERE service_id = ?`, f.ss[0].ID)

	_, _, body = f.do(t, "GET", "/admin", "127.0.0.1:50000")
	want(t, body,
		"Messages are paused", "1 held in the outbox", "Resume: send the 1 held",
		"1 open alert.", `href="/admin/alerts"`,
		"published · frozen", "Next: publish, Thu Dec 24, 9:00 am")
	if strings.Count(body, "Next: ") != 1 {
		t.Error("a service with every job done shows a next job")
	}
	_, _, body = f.do(t, "GET", "/admin/alerts", "127.0.0.1:50000")
	want(t, body, "Scheduled jobs that ran late (1)", "the publish ran 3 hours late", "Thu Dec 24, 10:00 am")
}
