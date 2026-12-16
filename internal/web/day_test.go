package web_test

import (
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/web"
)

// dayAt is the fixture served as of a moment, published, with Deacon
// Lane on the 9:30's standby list (with a mobile) and Elder Able, the
// seed's default day-of lead, leading both services.
func dayAt(t *testing.T, f fx, at time.Time) fx {
	t.Helper()
	s := &web.Server{TOTP: testTOTP, DB: f.d, Now: func() time.Time { return at }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	g := f
	g.h = s.Handler()
	return g
}

func dayFx(t *testing.T) fx {
	t.Helper()
	f := newFx(t)
	f.publish(t)
	lane := f.officerID(t, "Deacon Lane")
	if _, err := f.d.Exec(`UPDATE officers SET mobile = '+14075550102' WHERE id = ?`, lane); err != nil {
		t.Fatal(err)
	}
	// Free Lane, if he serves in the 9:30, so he can stand by.
	if _, err := f.d.Exec(`UPDATE assignments SET officer_id = NULL, state = 'open' WHERE officer_id = ? AND service_id = ?`, lane, f.ss[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, '2026-12-24T15:00:00Z')`, f.ss[0].ID, lane); err != nil {
		t.Fatal(err)
	}
	return f
}

var (
	sunday     = time.Date(2027, 1, 3, 8, 0, 0, 0, lineup.Zone)
	beforeDay  = time.Date(2027, 1, 2, 10, 0, 0, 0, lineup.Zone)
	beforeOpen = time.Date(2027, 1, 1, 16, 0, 0, 0, lineup.Zone)
	afterDay   = time.Date(2027, 1, 4, 0, 5, 0, 0, lineup.Zone)
)

func as(t *testing.T, f fx, kind, name string, at time.Time, mfa bool) *browse {
	return &browse{f: f, cookie: sessionFor(t, f.d, kind, name, at, mfa), remote: "192.0.2.30:5000"}
}

func dayPath(f fx, svc int) string { return "/day/" + strconv.FormatInt(f.ss[svc].ID, 10) }

var reForm = regexp.MustCompile(`(?s)<form method="post" action="([^"]+)"[^>]*>(.*?)</form>`)
var reHidden = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
var reHref = regexp.MustCompile(`href="(/day/[^"]+)"`)

// tapForm finds the form whose content holds label, as a tap on its
// button would send it.
func tapForm(t *testing.T, body, label string) (string, url.Values) {
	t.Helper()
	for _, m := range reForm.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[2], label) {
			v := url.Values{}
			for _, h := range reHidden.FindAllStringSubmatch(m[2], -1) {
				v.Set(h[1], html.UnescapeString(h[2]))
			}
			return html.UnescapeString(m[1]), v
		}
	}
	t.Fatalf("no form with %q in:\n%s", label, body)
	return "", nil
}

// tapLink finds the day-of link whose text (or hidden text) holds label.
func tapLink(t *testing.T, body, label string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)href="(/day/[^"]+)"[^>]*>([^<]*(?:<span class="visually-hidden">[^<]*</span>)?)</a>`)
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[2], label) {
			return html.UnescapeString(m[1])
		}
	}
	t.Fatalf("no link %q", label)
	return ""
}

// DAY-2, STB-6, ACC-7: the lead sees every position with the man and his
// status, check-in buttons on the day, and the standby list in sign-up
// order with call and text; a viewer sees names only and no controls;
// other officers, and the 11:00's lead on the 9:30, are refused. Opening
// it changes nothing (ACC-5).
func TestDayView(t *testing.T) {
	f := dayFx(t)
	g := dayAt(t, f, sunday)
	able := as(t, g, "officer", "Elder Able", sunday, false)
	path := dayPath(f, 0)

	before := f.count(t, `SELECT (SELECT count(*) FROM check_ins) + (SELECT count(*) FROM outbox) + (SELECT count(*) FROM assignment_events)`)
	w := able.req(t, "GET", path, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("lead: %d", w.Code)
	}
	body := w.Body.String()
	want(t, body, "Day-of view: 1st service", "Wayside 8 (W8)", "Not yet confirmed", "Deacon Lane",
		`href="tel:&#43;14075550102"`, `href="sms:&#43;14075550102"`, `href="tel:&#43;14075550101"`, "Put in a position",
		`action="/day/`+strconv.FormatInt(f.ss[0].ID, 10)+`/here"`, "Change<span", "0 checked in", `href="#standby-title"`)
	if after := f.count(t, `SELECT (SELECT count(*) FROM check_ins) + (SELECT count(*) FROM outbox) + (SELECT count(*) FROM assignment_events)`); after != before {
		t.Error("opening the page changed something")
	}

	ford := as(t, g, "staff", "Assistant Ford", sunday, false)
	w = ford.req(t, "GET", path, nil)
	body = w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "Deacon Lane") || !strings.Contains(body, "Not checked in") {
		t.Fatalf("viewer: %d", w.Code)
	}
	for _, bad := range []string{"tel:", "sms:", "555", "@example.org", `action="/day/`, "Put in a position", "Change<span"} {
		if strings.Contains(body, bad) {
			t.Errorf("viewer's page holds %q", bad)
		}
	}

	if w := as(t, g, "officer", "Deacon Zeller", sunday, false).req(t, "GET", path, nil); w.Code != http.StatusForbidden {
		t.Errorf("another officer: %d", w.Code)
	}
	if _, err := f.d.Exec(`UPDATE services SET day_of_lead_id = (SELECT id FROM officers WHERE name = 'Elder Bishop') WHERE id = ?`, f.ss[1].ID); err != nil {
		t.Fatal(err)
	}
	bishop := as(t, g, "officer", "Elder Bishop", sunday, false)
	if w := bishop.req(t, "GET", path, nil); w.Code != http.StatusForbidden {
		t.Errorf("the 11:00's lead on the 9:30: %d", w.Code)
	}
	if w := bishop.req(t, "GET", dayPath(f, 1), nil); w.Code != http.StatusOK {
		t.Errorf("the 11:00's lead on the 11:00: %d", w.Code)
	}
	if w := able.req(t, "GET", dayPath(f, 1), nil); w.Code != http.StatusForbidden {
		t.Errorf("Able on the 11:00 he no longer leads: %d", w.Code)
	}
	// An administrator needs the app step first; then he acts like the lead.
	if w := as(t, g, "staff", "Admin Avery", sunday, false).req(t, "GET", path, nil); w.Code != http.StatusSeeOther {
		t.Errorf("admin without the app step: %d", w.Code)
	}
	body = as(t, g, "staff", "Admin Avery", sunday, true).req(t, "GET", path, nil).Body.String()
	want(t, body, `href="sms:&#43;14075550102"`, "Put in a position", "Back to the service")

	// Outside the window: the page says so and shows no lineup.
	for at, words := range map[time.Time]string{beforeOpen: "opens at the deadline", afterDay: "day has ended"} {
		b := as(t, dayAt(t, f, at), "officer", "Elder Able", at, false)
		body := b.req(t, "GET", path, nil).Body.String()
		if !strings.Contains(body, words) || strings.Contains(body, "tel:") {
			t.Errorf("at %v: want %q and no numbers", at, words)
		}
	}
	// Before the day: no check-in.
	body = as(t, dayAt(t, f, beforeDay), "officer", "Elder Able", beforeDay, false).req(t, "GET", path, nil).Body.String()
	if strings.Contains(body, "/here") || !strings.Contains(body, "Check-in opens on the day") {
		t.Error("check-in offered before the day")
	}
}

// DAY-2: the lead marks a man here and clears it, on the day only, for a
// man in the service; a viewer can't.
func TestDayCheckIn(t *testing.T) {
	f := dayFx(t)
	g := dayAt(t, f, sunday)
	able := as(t, g, "officer", "Elder Able", sunday, false)
	path := dayPath(f, 0)
	w8 := f.at(t, 0, "W8")

	action, form := tapForm(t, able.req(t, "GET", path, nil).Body.String(), "Here<span class=\"visually-hidden\">: "+w8.Name)
	w := able.req(t, "POST", action, form)
	if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "?done=checked-in#o"+strconv.FormatInt(w8.OfficerID, 10)) {
		t.Fatalf("check in: %d %s", w.Code, w.Header().Get("Location"))
	}
	body := able.req(t, "GET", path+"?done=checked-in", nil).Body.String()
	want(t, body, "Checked in.", "1 checked in", "Clear<span")
	if n := f.count(t, `SELECT count(*) FROM check_ins`); n != 1 {
		t.Fatalf("marks = %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM assignment_events WHERE actor LIKE 'officer:%'`); n != 0 {
		t.Error("a check-in went into the history")
	}
	action, form = tapForm(t, body, "Clear<span class=\"visually-hidden\"> "+w8.Name)
	if w := able.req(t, "POST", action, form); w.Code != http.StatusSeeOther {
		t.Fatalf("clear: %d", w.Code)
	}
	if n := f.count(t, `SELECT count(*) FROM check_ins`); n != 0 {
		t.Errorf("marks after clearing = %d", n)
	}
	// A standby man can be checked in; a man not in the service can't.
	lane := strconv.FormatInt(f.officerID(t, "Deacon Lane"), 10)
	if w := able.req(t, "POST", path+"/here", url.Values{"officer": {lane}, "on": {"1"}}); w.Code != http.StatusSeeOther {
		t.Errorf("standby man: %d", w.Code)
	}
	zeller := strconv.FormatInt(f.officerID(t, "Deacon Zeller"), 10)
	if w := able.req(t, "POST", path+"/here", url.Values{"officer": {zeller}, "on": {"1"}}); w.Code != http.StatusNotFound {
		t.Errorf("a man not in the service: %d", w.Code)
	}
	ford := as(t, g, "staff", "Assistant Ford", sunday, false)
	if w := ford.req(t, "POST", path+"/here", url.Values{"officer": {lane}, "on": {"0"}}); w.Code != http.StatusForbidden {
		t.Errorf("viewer: %d", w.Code)
	}
	// Before the day, check-in is refused.
	early := as(t, dayAt(t, f, beforeDay), "officer", "Elder Able", beforeDay, false)
	if w := early.req(t, "POST", path+"/here", url.Values{"officer": {lane}, "on": {"0"}}); w.Code != http.StatusConflict {
		t.Errorf("before the day: %d", w.Code)
	}
	if n := f.count(t, `SELECT count(*) FROM check_ins`); n != 1 {
		t.Errorf("marks = %d, want Lane's", n)
	}
}

// DAY-3, STB-7: on the day the lead reassigns a position in 2 taps from
// the check-in view (Change, then the man) and puts a standby man in a
// position in 2 taps (Put in a position, then the position); nobody is
// emailed. Before the day a replacement takes 3 taps with the
// confirmation, and the men are emailed.
func TestDayTaps(t *testing.T) {
	f := dayFx(t)
	g := dayAt(t, f, sunday)
	able := as(t, g, "officer", "Elder Able", sunday, false)
	path := dayPath(f, 0)
	outbox := f.count(t, `SELECT count(*) FROM outbox`)

	// Change W8 to Deacon Young (not serving in the 9:30).
	w8 := f.at(t, 0, "W8")
	view := able.req(t, "GET", path, nil).Body.String()
	taps := 0
	page := able.req(t, "GET", tapLink(t, view, "Change<span class=\"visually-hidden\"> W8"), nil) // tap 1
	taps++
	if page.Code != http.StatusOK {
		t.Fatalf("chooser: %d", page.Code)
	}
	want(t, page.Body.String(), "On standby", "Deacon Lane", "Leave it empty")
	action, form := tapForm(t, page.Body.String(), "Deacon Young")
	w := able.req(t, "POST", action, form) // tap 2
	taps++
	if w.Code != http.StatusSeeOther {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if taps > 3 {
		t.Errorf("%d taps", taps)
	}
	if a := f.state(t, w8); a.Name != "Deacon Young" || a.State != lineup.Confirmed {
		t.Errorf("W8 = %+v", a)
	}
	// The browser drops the #anchor from the request.
	loc, _, _ := strings.Cut(w.Header().Get("Location"), "#")
	body := able.req(t, "GET", loc, nil).Body.String()
	want(t, body, "Nobody is emailed today")

	// Put standby man Lane in W8, in place of Young.
	taps = 0
	page = able.req(t, "GET", tapLink(t, body, "Put in a position<span class=\"visually-hidden\">: Deacon Lane"), nil) // tap 1
	taps++
	want(t, page.Body.String(), "Where does Deacon Lane serve?", "Filled positions", "in place of Deacon Young")
	action, form = tapForm(t, page.Body.String(), "Wayside 8 (W8)")
	if w := able.req(t, "POST", action, form); w.Code != http.StatusSeeOther { // tap 2
		t.Fatalf("put in: %d", w.Code)
	}
	taps++
	if a := f.state(t, w8); a.Name != "Deacon Lane" || a.State != lineup.Confirmed || taps > 3 {
		t.Errorf("W8 = %+v after %d taps", a, taps)
	}
	if f.onStandby(t, 0, "Deacon Lane") {
		t.Error("Lane still on standby")
	}
	if n := f.count(t, `SELECT count(*) FROM outbox`); n != outbox {
		t.Errorf("%d messages queued on the day", n-outbox)
	}
	// No swaps: a man serving elsewhere in the service is refused.
	w7 := f.at(t, 0, "W7")
	w = able.req(t, "POST", path+"/positions/"+strconv.FormatInt(w7.ID, 10)+"/move",
		url.Values{"officer": {strconv.FormatInt(f.officerID(t, "Deacon Lane"), 10)}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "serve here: he may be unavailable") {
		t.Errorf("swap: %d", w.Code)
	}

	// Before the day: Change, the man, then the confirmation (3 taps),
	// and the men are emailed.
	early := as(t, dayAt(t, f, beforeDay), "officer", "Elder Able", beforeDay, false)
	w9 := f.at(t, 0, "W9")
	taps = 0
	view = early.req(t, "GET", path, nil).Body.String()
	page = early.req(t, "GET", tapLink(t, view, "Change<span class=\"visually-hidden\"> W9"), nil)
	taps++
	action, form = tapForm(t, page.Body.String(), "Deacon Yates")
	w = early.req(t, "POST", action, form)
	taps++
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Confirm the change") {
		t.Fatalf("before the day: %d", w.Code)
	}
	if a := f.state(t, w9); a.OfficerID != w9.OfficerID {
		t.Error("changed before confirming")
	}
	action, form = tapForm(t, w.Body.String(), "Yes, make the change")
	if w := early.req(t, "POST", action, form); w.Code != http.StatusSeeOther {
		t.Fatalf("confirm: %d", w.Code)
	}
	taps++
	if a := f.state(t, w9); a.Name != "Deacon Yates" || a.State != lineup.Assigned || taps > 3 {
		t.Errorf("W9 = %+v after %d taps", a, taps)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox`) - outbox; n != 2 {
		t.Errorf("%d messages before the day, want 2 (removed, placed)", n)
	}
	// A viewer can't open a chooser to change anything.
	ford := as(t, g, "staff", "Assistant Ford", sunday, false)
	if body := ford.req(t, "GET", path+"/positions/"+strconv.FormatInt(w9.ID, 10), nil).Body.String(); strings.Contains(body, "<button type=\"submit\" class=\"button secondary\">") {
		t.Error("a viewer's chooser has buttons")
	}
}

// DAY-2: the lead finds his services on My page; a viewer finds the
// views open now; the administrator's service page links to it.
func TestDayLinks(t *testing.T) {
	f := dayFx(t)
	g := dayAt(t, f, beforeOpen)
	body := as(t, g, "officer", "Elder Able", beforeOpen, false).req(t, "GET", "/me", nil).Body.String()
	want(t, body, "Services you lead", "opens at the deadline, Fri Jan 1, 5:00 pm")
	if strings.Contains(body, `href="/day/`) {
		t.Error("a link before the view opens")
	}
	if body := as(t, g, "staff", "Assistant Ford", beforeOpen, false).req(t, "GET", "/me", nil).Body.String(); strings.Contains(body, "Lineups on the day") {
		t.Error("viewer sees views not yet open")
	}
	g = dayAt(t, f, sunday)
	want(t, as(t, g, "officer", "Elder Able", sunday, false).req(t, "GET", "/me", nil).Body.String(), `href="`+dayPath(f, 0)+`"`, `href="`+dayPath(f, 1)+`"`)
	want(t, as(t, g, "staff", "Assistant Ford", sunday, false).req(t, "GET", "/me", nil).Body.String(), "Lineups on the day", `href="`+dayPath(f, 0)+`"`)
	if body := as(t, g, "officer", "Elder Bishop", sunday, false).req(t, "GET", "/me", nil).Body.String(); strings.Contains(body, "Services you lead") {
		t.Error("a man who leads nothing sees the section")
	}
	_, admin := f.get(t, "/admin/services/"+strconv.FormatInt(f.ss[0].ID, 10))
	want(t, admin, `href="`+dayPath(f, 0)+`"`)
}
