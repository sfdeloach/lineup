package web_test

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/totp"
)

// get fetches an admin page as the signed-in administrator's browser
// would, checking it meets the accessibility baseline (NFR-2) when it
// is HTML.
func (f fx) get(t *testing.T, path string) (int, string) {
	t.Helper()
	code, h, body := f.do(t, "GET", path, "127.0.0.1:50000")
	if strings.HasPrefix(h.Get("Content-Type"), "text/html") && code != http.StatusForbidden {
		checkA11y(t, path, body)
	}
	return code, body
}

// post submits an admin form from the same origin, as the signed-in
// administrator's browser does, with the session's form token.
func (f fx) post(t *testing.T, path string, form url.Values, hdr ...string) (int, http.Header, string) {
	t.Helper()
	if f.cookie != "" && form.Get("csrf") == "" {
		form = cloneValues(form)
		form.Set("csrf", auth.CSRF(f.cookie))
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.RemoteAddr = "127.0.0.1:50000"
	r.Host = "127.0.0.1:8080"
	if f.cookie != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.cookie})
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	body := w.Body.String()
	if strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") && w.Code < 500 {
		checkA11y(t, "POST "+path, body)
	}
	return w.Code, w.Header(), body
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

func (f fx) officer(t *testing.T, name string) officer.Officer {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func wantRedirect(t *testing.T, code int, h http.Header, location string) {
	t.Helper()
	if code != http.StatusSeeOther || h.Get("Location") != location {
		t.Errorf("got %d to %q, want 303 to %q", code, h.Get("Location"), location)
	}
}

func contains(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("page missing %q", w)
		}
	}
}

var (
	reID       = regexp.MustCompile(`\sid="([^"]+)"`)
	reControl  = regexp.MustCompile(`<(input|select|textarea)\b[^>]*>`)
	reAttr     = func(name string) *regexp.Regexp { return regexp.MustCompile(`\s` + name + `="([^"]*)"`) }
	reH1       = regexp.MustCompile(`<h1\b`)
	reDescribe = reAttr("aria-describedby")
)

// checkA11y is the NFR-2 baseline every admin page is held to: a
// language, a title and one h1, a skip link, unique ids, a label for
// every control, and aria-describedby pointing at things that exist.
// Contrast, tap targets and the phone layout are checked by hand.
func checkA11y(t *testing.T, page, body string) {
	t.Helper()
	if !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, "<title>") {
		t.Errorf("%s: no lang or title", page)
	}
	if n := len(reH1.FindAllString(body, -1)); n != 1 {
		t.Errorf("%s: %d h1 elements, want 1", page, n)
	}
	if !strings.Contains(body, `href="#main"`) || !strings.Contains(body, `id="main"`) {
		t.Errorf("%s: no skip link", page)
	}
	ids := map[string]bool{}
	for _, m := range reID.FindAllStringSubmatch(body, -1) {
		if ids[m[1]] {
			t.Errorf("%s: id %q used twice", page, m[1])
		}
		ids[m[1]] = true
	}
	for _, c := range reControl.FindAllString(body, -1) {
		if strings.Contains(c, `type="hidden"`) {
			continue
		}
		id := reAttr("id").FindStringSubmatch(c)
		if id == nil {
			t.Errorf("%s: control without an id: %s", page, c)
			continue
		}
		if !strings.Contains(body, `<label for="`+id[1]+`"`) {
			t.Errorf("%s: no label for %s", page, id[1])
		}
	}
	for _, m := range reDescribe.FindAllStringSubmatch(body, -1) {
		for _, id := range strings.Fields(m[1]) {
			if !ids[id] {
				t.Errorf("%s: aria-describedby names missing id %q", page, id)
			}
		}
	}
}

// Every form on an admin, sign-in or signed-in page carries the
// session's form token through the "csrf" template (CSRF).
func TestEveryAdminFormHasCSRFSlot(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(dbtest.RepoRoot(t), "internal", "web", "templates", "*.html"))
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		switch filepath.Base(file) {
		case "action.html", "filled.html", "message.html", "guide.html", "layout.html":
			continue // pages behind emailed links: each link carries its own token
		}
		forms, slots := strings.Count(s, "<form"), strings.Count(s, `{{template "csrf"`)
		if forms != slots {
			t.Errorf("%s: %d forms, %d csrf slots", filepath.Base(file), forms, slots)
		}
	}
}

// ACC-1, ACC-6: admin screens need a signed-in administrator past the
// app step, and refuse a POST from another site in the same browser or
// without the session's form token. Other machines are fine now.
func TestAdminGuards(t *testing.T) {
	f := newFx(t)
	anon := fx{d: f.d, h: f.h}
	code, h, _ := anon.do(t, "GET", "/admin/officers?x=1", "192.0.2.10:50000")
	wantRedirect(t, code, h, "/signin?next=%2Fadmin%2Fofficers%3Fx%3D1")
	if code, _, _ := f.do(t, "GET", "/admin/officers", "192.0.2.10:50000"); code != http.StatusOK {
		t.Errorf("signed in, from another machine: %d", code)
	}

	form := url.Values{"name": {"Elder Rook"}, "office": {"RE"}, "email": {"elder.rook@example.org"}}
	if code, _, _ := f.post(t, "/admin/officers", form, "Sec-Fetch-Site", "cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site POST: %d", code)
	}
	if code, _, _ := f.post(t, "/admin/officers", form, "Sec-Fetch-Site", "", "Origin", "https://evil.example.org"); code != http.StatusForbidden {
		t.Errorf("cross-origin POST: %d", code)
	}
	// An old browser sends neither header: the form token still stops it.
	for _, tok := range []string{"wrong", auth.CSRF(adminSession(t, f.d, now))} {
		bad := cloneValues(form)
		bad.Set("csrf", tok)
		if code, _, body := f.post(t, "/admin/officers", bad, "Sec-Fetch-Site", ""); code != http.StatusForbidden || !strings.Contains(body, "out of date") {
			t.Errorf("POST with token %q: %d", tok, code)
		}
	}
	if code, h, _ := anon.post(t, "/admin/officers", form); code != http.StatusSeeOther || h.Get("Location") != "/signin" {
		t.Errorf("POST not signed in: %d %q", code, h.Get("Location"))
	}
	if _, err := officer.ByName(context.Background(), f.d, "Elder Rook"); err == nil {
		t.Fatal("a refused POST made the change")
	}
	code, h, _ = f.post(t, "/admin/officers", form)
	wantRedirect(t, code, h, "/admin/officers?done=officer-added")
}

// OFF-1, ACC-7, ACC-8, NFR-2: the officer list shows contacts to the
// administrator; adding and editing redirect after the change and log
// it; a refused form comes back with its values and each problem.
func TestOfficerScreens(t *testing.T) {
	f := newFx(t)
	code, body := f.get(t, "/admin/officers")
	if code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	contains(t, body, "Elder Able", "elder.able@example.org", `href="tel:&#43;14075550101"`, "(407) 555-0101",
		`aria-current="page">Officers`, `href="/admin/officers/new"`)
	if strings.Contains(body, "Deacon Nash") {
		t.Error("the inactive officer is in the active list")
	}
	_, body = f.get(t, "/admin/officers?show=inactive")
	contains(t, body, "Deacon Nash")
	f.get(t, "/admin/officers/new")

	code, _, body = f.post(t, "/admin/officers", url.Values{"name": {"Deacon Quill"}, "office": {"DEACON"},
		"email": {"not-an-email"}, "mobile": {"555"}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("bad form: %d", code)
	}
	contains(t, body, "<title>Error: Add an officer", "There is a problem", `href="#f-team"`, `href="#f-email"`,
		`value="Deacon Quill"`, `value="not-an-email"`, `aria-invalid="true"`, `id="f-email-error"`)

	code, h, _ := f.post(t, "/admin/officers", url.Values{"name": {"Deacon Quill"}, "office": {"DEACON"}, "team": {"B"},
		"email": {"deacon.quill@example.org"}, "mobile": {"407.555.0144"}})
	wantRedirect(t, code, h, "/admin/officers?done=officer-added")
	q := f.officer(t, "Deacon Quill")
	if q.Mobile != "+14075550144" || q.Team != "B" || !q.Active {
		t.Errorf("added %+v", q)
	}
	_, body = f.get(t, "/admin/officers?done=officer-added")
	contains(t, body, `role="status">Officer added.`)

	path := "/admin/officers/" + itoa(q.ID)
	_, body = f.get(t, path)
	contains(t, body, `value="Deacon Quill"`, `value="(407) 555-0144"`, `value="B" checked`, "Deactivate Deacon Quill")

	// Changing him to an RE drops his team; an email in use is refused.
	code, h, _ = f.post(t, path, url.Values{"name": {"Elder Quill"}, "office": {"RE"}, "team": {"B"},
		"email": {"deacon.quill@example.org"}})
	wantRedirect(t, code, h, "/admin/officers?done=officer-saved")
	if q = f.officer(t, "Elder Quill"); q.Office != officer.RE || q.Team != "" || q.Mobile != "" {
		t.Errorf("edited %+v", q)
	}
	code, _, body = f.post(t, path, url.Values{"name": {"Elder Quill"}, "office": {"RE"}, "email": {"elder.able@example.org"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Someone else already uses this email address.") {
		t.Errorf("email in use: %d", code)
	}

	// OFF-5: a deacon on a base roster keeps his office.
	baker := f.officer(t, "Deacon Baker")
	code, _, body = f.post(t, "/admin/officers/"+itoa(baker.ID), url.Values{"name": {"Deacon Baker"}, "office": {"RE"},
		"email": {baker.Email}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "base rosters") {
		t.Errorf("office change on a roster: %d", code)
	}

	es, _ := audit.List(context.Background(), f.d, 10)
	if len(es) != 2 || es[0].Actor != f.adminRef(t) || es[0].Subject != "Elder Quill" || es[1].Action != "create" {
		t.Errorf("audit %+v", es)
	}
	if code, _ := f.get(t, "/admin/officers/9999"); code != http.StatusNotFound {
		t.Errorf("missing officer: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// OFF-10: the export has every officer, mobiles readable, and cells a
// spreadsheet would read as formulas made harmless.
func TestOfficerCSV(t *testing.T) {
	f := newFx(t)
	f.post(t, "/admin/officers", url.Values{"name": {"=HYPERLINK(\"x\")"}, "office": {"RE"}, "email": {"elder.odd@example.org"}})
	code, h, body := f.do(t, "GET", "/admin/officers.csv", "127.0.0.1:50000")
	if code != http.StatusOK || h.Get("Content-Type") != "text/csv; charset=utf-8" ||
		!strings.Contains(h.Get("Content-Disposition"), "officers.csv") {
		t.Fatalf("%d %v", code, h)
	}
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rows[0], ",") != "Name,Office,Team,Active,Email,Mobile" {
		t.Errorf("header %v", rows[0])
	}
	all, _ := officer.List(context.Background(), f.d)
	if len(rows) != len(all)+1 {
		t.Errorf("%d rows for %d officers", len(rows)-1, len(all))
	}
	found := map[string][]string{}
	for _, r := range rows[1:] {
		found[r[0]] = r
	}
	if r := found["Elder Able"]; r == nil || r[5] != "(407) 555-0101" || r[3] != "yes" {
		t.Errorf("Elder Able: %v", r)
	}
	if found[`'=HYPERLINK("x")`] == nil {
		t.Errorf("formula not guarded: %v", rows)
	}
	if r := found["Deacon Nash"]; r == nil || r[3] != "no" {
		t.Errorf("inactive officer: %v", r)
	}
}

// OFF-3, ACC-5: the deactivate page says what will happen and changes
// nothing; the POST does it; reactivating brings him back.
func TestDeactivateScreens(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	if _, err := f.d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	able := f.officer(t, "Elder Able")
	path := "/admin/officers/" + itoa(able.ID)
	for range 2 {
		_, body := f.get(t, path+"/deactivate")
		contains(t, body, "Deactivate Elder Able?", "open his 2 upcoming positions", "offered to others in the usual order",
			"leave no default day-of lead", "home position L1", "Nothing has changed yet")
	}
	if f.officer(t, "Elder Able").Active != true || f.at(t, 0, "L1").State != lineup.Assigned {
		t.Fatal("opening the page changed something")
	}
	code, h, _ := f.post(t, path+"/deactivate", nil)
	wantRedirect(t, code, h, path+"?done=officer-deactivated")
	if f.officer(t, "Elder Able").Active || f.at(t, 0, "L1").State != lineup.Open {
		t.Error("not deactivated")
	}
	_, body := f.get(t, path+"?done=officer-deactivated")
	contains(t, body, "Officer deactivated.", "Reactivate Elder Able")
	_, body = f.get(t, "/admin/alerts")
	contains(t, body, "Elder Able was deactivated.")
	code, h, _ = f.get2(t, path+"/deactivate")
	wantRedirect(t, code, h, path)

	code, h, _ = f.post(t, path+"/reactivate", nil)
	wantRedirect(t, code, h, path+"?done=officer-reactivated")
	if !f.officer(t, "Elder Able").Active {
		t.Error("not reactivated")
	}

	// ACC-3: the last administrator.
	if err := access.Grant(ctx, f.d, person.OfficerRef(able.ID), access.Admin, "cli"); err != nil {
		t.Fatal(err)
	}
	avery, _ := staff.ByName(ctx, f.d, "Admin Avery")
	code, h, _ = f.post(t, "/admin/staff/"+itoa(avery.ID)+"/deactivate", nil)
	wantRedirect(t, code, h, "/admin/staff/"+itoa(avery.ID)+"?done=staff-deactivated")
	// Avery deactivated himself, so he is signed out (ACC-9).
	if code, _, _ := f.do(t, "GET", "/admin", ""); code != http.StatusSeeOther {
		t.Errorf("deactivated administrator still signed in: %d", code)
	}
	f.cookie = sessionFor(t, f.d, "officer", "Elder Able", now, true)
	code, _, body = f.post(t, path+"/deactivate", nil)
	if code != http.StatusConflict || !strings.Contains(body, "Elder Able is the last active administrator") {
		t.Errorf("last admin: %d", code)
	}
	if !f.officer(t, "Elder Able").Active {
		t.Error("the last administrator was deactivated")
	}
}

func (f fx) get2(t *testing.T, path string) (int, http.Header, string) {
	t.Helper()
	return f.do(t, "GET", path, "127.0.0.1:50000")
}

// OFF-1, OFF-9, ACC-3: staff are added and edited by name and email,
// and the last administrator can't be deactivated.
func TestStaffScreens(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, body := f.get(t, "/admin/staff")
	contains(t, body, "Admin Avery", "Administrator", "Assistant Ford", "Viewer")
	f.get(t, "/admin/staff/new")
	code, _, body := f.post(t, "/admin/staff", url.Values{"name": {""}, "email": {"elder.able@example.org"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter a name.") {
		t.Errorf("bad form: %d", code)
	}
	code, h, _ := f.post(t, "/admin/staff", url.Values{"name": {"Assistant Vale"}, "email": {"assistant.vale@example.org"}})
	wantRedirect(t, code, h, "/admin/staff?done=staff-added")
	vale, err := staff.ByName(ctx, f.d, "Assistant Vale")
	if err != nil || !vale.Active {
		t.Fatalf("added %+v, %v", vale, err)
	}
	code, h, _ = f.post(t, "/admin/staff/"+itoa(vale.ID), url.Values{"name": {"Assistant Vail"}, "email": {"assistant.vale@example.org"}})
	wantRedirect(t, code, h, "/admin/staff?done=staff-saved")
	f.get(t, "/admin/staff/"+itoa(vale.ID))

	avery, _ := staff.ByName(ctx, f.d, "Admin Avery")
	code, _, body = f.post(t, "/admin/staff/"+itoa(avery.ID)+"/deactivate", nil)
	if code != http.StatusConflict || !strings.Contains(body, "last active administrator") {
		t.Errorf("last admin: %d", code)
	}
}

// ACC-3, OFF-9, ACC-8: roles are granted and revoked from the screen;
// viewers are staff only; the last administrator stays.
func TestRolesScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, body := f.get(t, "/admin/roles")
	contains(t, body, "Administrators", "Admin Avery", "Assistant Ford", `<option value="officer:`)
	able := person.OfficerRef(f.officer(t, "Elder Able").ID).String()
	avery, _ := staff.ByName(ctx, f.d, "Admin Avery")

	code, _, body := f.post(t, "/admin/roles", url.Values{"role": {"viewer"}, "person": {able}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Only staff can be viewers") {
		t.Errorf("officer as viewer: %d", code)
	}
	code, _, _ = f.post(t, "/admin/roles", url.Values{"role": {"admin"}, "person": {""}})
	if code != http.StatusUnprocessableEntity {
		t.Errorf("nobody chosen: %d", code)
	}
	code, _, body = f.post(t, "/admin/roles/revoke", url.Values{"role": {"admin"}, "person": {person.StaffRef(avery.ID).String()}})
	if code != http.StatusConflict || !strings.Contains(body, "last active administrator") {
		t.Errorf("revoke last admin: %d", code)
	}
	code, h, _ := f.post(t, "/admin/roles", url.Values{"role": {"admin"}, "person": {able}})
	wantRedirect(t, code, h, "/admin/roles?done=granted")
	code, h, _ = f.post(t, "/admin/roles/revoke", url.Values{"role": {"admin"}, "person": {person.StaffRef(avery.ID).String()}})
	wantRedirect(t, code, h, "/admin/roles?done=revoked")
	admins, _ := access.Holders(ctx, f.d, access.Admin)
	if len(admins) != 1 || admins[0].Name != "Elder Able" {
		t.Errorf("admins = %+v", admins)
	}
	es, _ := audit.List(ctx, f.d, 5)
	if len(es) != 2 || es[0].Action != "revoke admin" || es[1].Action != "grant admin" {
		t.Errorf("audit %+v", es)
	}
}

// NFR-13: the fallback packet's mailbox is a staff record given the
// packet role on the Roles screen; an officer is refused; the grant is
// audited.
func TestRolesScreenPacket(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, body := f.get(t, "/admin/roles")
	contains(t, body, "Fallback packet mailbox", "Send the fallback packet to", "delete messages older than 30 days")
	able := person.OfficerRef(f.officer(t, "Elder Able").ID).String()
	code, _, body := f.post(t, "/admin/roles", url.Values{"role": {"packet"}, "person": {able}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Only a staff record can receive the fallback packet") {
		t.Errorf("officer as packet mailbox: %d", code)
	}
	// The seed's mailbox is replaced by another staff record.
	box, _ := staff.ByName(ctx, f.d, "Fallback Mailbox")
	code, h, _ := f.post(t, "/admin/roles/revoke", url.Values{"role": {"packet"}, "person": {person.StaffRef(box.ID).String()}})
	wantRedirect(t, code, h, "/admin/roles?done=revoked")
	ford, _ := staff.ByName(ctx, f.d, "Assistant Ford")
	code, h, _ = f.post(t, "/admin/roles", url.Values{"role": {"packet"}, "person": {person.StaffRef(ford.ID).String()}})
	wantRedirect(t, code, h, "/admin/roles?done=granted")
	hs, _ := access.Holders(ctx, f.d, access.Packet)
	if len(hs) != 1 || hs[0].Name != "Assistant Ford" {
		t.Errorf("packet holders = %+v", hs)
	}
	es, _ := audit.List(ctx, f.d, 1)
	if es[0].Action != "grant packet" || strings.Contains(es[0].Detail, "@") {
		t.Errorf("audit %+v", es[0])
	}
	code, h, _ = f.post(t, "/admin/roles/revoke", url.Values{"role": {"packet"}, "person": {person.StaffRef(ford.ID).String()}})
	wantRedirect(t, code, h, "/admin/roles?done=revoked")
}

// DAY-1: the default lead and each service's own lead are set from the
// screen, with a warning when a lead has no mobile (CRC-7).
func TestLeadsScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, body := f.get(t, "/admin/leads")
	contains(t, body, "Now: <strong>Elder Able</strong>", "The default (Elder Able)")
	archer := f.officer(t, "Elder Archer")
	code, h, _ := f.post(t, "/admin/leads/default", url.Values{"officer": {itoa(archer.ID)}})
	wantRedirect(t, code, h, "/admin/leads?done=lead-saved")
	_, body = f.get(t, "/admin/leads?done=lead-saved")
	contains(t, body, "Day-of lead saved.", "He has no mobile number")

	bishop := f.officer(t, "Elder Bishop")
	sid := itoa(f.ss[1].ID)
	code, h, _ = f.post(t, "/admin/leads/"+sid, url.Values{"officer": {itoa(bishop.ID)}})
	wantRedirect(t, code, h, "/admin/leads?done=lead-saved")
	if lead, _ := dayof.Lead(ctx, f.d, f.ss[1].ID); lead.Name != "Elder Bishop" {
		t.Errorf("service 2 lead = %s", lead.Name)
	}
	f.post(t, "/admin/leads/"+sid, url.Values{"officer": {""}})
	if lead, _ := dayof.Lead(ctx, f.d, f.ss[1].ID); lead.Name != "Elder Archer" {
		t.Errorf("back to default: %s", lead.Name)
	}
	nash := f.officer(t, "Deacon Nash")
	code, _, body = f.post(t, "/admin/leads/default", url.Values{"officer": {itoa(nash.ID)}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "must be an active officer") {
		t.Errorf("inactive lead: %d", code)
	}
	if code, _ := f.get(t, "/admin/leads/999"); code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
		t.Errorf("GET a lead form: %d", code)
	}
}

// ACC-8: the audit page lists changes by name, never contact details.
func TestAuditScreen(t *testing.T) {
	f := newFx(t)
	able := f.officer(t, "Elder Able")
	f.post(t, "/admin/officers/"+itoa(able.ID), url.Values{"name": {"Elder Able"}, "office": {"RE"},
		"email": {"elder.able2@example.org"}, "mobile": {"(407) 555-0102"}})
	_, body := f.get(t, "/admin/audit")
	contains(t, body, "Officer Elder Able", "update: email changed; mobile changed", "kept for 12 months")
	main := body[strings.Index(body, "<main"):]
	if strings.Contains(main, "@example.org") || strings.Contains(main, "555-01") {
		t.Error("the audit page shows contact details")
	}
}

// ACC-7: officer pages never show an email address or phone number,
// apart from the day-of lead's on the after-deadline release page (see
// TestLateReleaseShowsLeadToCall).
func TestOfficerPagesShowNoContacts(t *testing.T) {
	f := newFx(t)
	if _, err := f.d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	able := f.at(t, 0, "L1") // Elder Able, who has a mobile
	for _, action := range []string{token.Confirm, token.Release} {
		link := f.link(t, able, action, now.Add(240*time.Hour))
		_, _, page := f.do(t, "GET", "/a/"+link, "")
		_, _, done := f.do(t, "POST", "/a/"+link, "")
		for _, body := range []string{page, done} {
			if strings.Contains(body, "@example.org") || strings.Contains(body, "555-01") || strings.Contains(body, "4075550") {
				t.Errorf("%s page shows contact details", action)
			}
		}
	}
	_, _, guide := f.do(t, "GET", "/guide/L1", "")
	if strings.Contains(guide, "@") || strings.Contains(guide, "555") {
		t.Error("guide shows contact details")
	}
}

// ACC-6: an administrator resets a fellow administrator's app from the
// Roles screen, after a confirmation page; he is signed out everywhere.
func TestTOTPResetScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	able := person.OfficerRef(f.officer(t, "Elder Able").ID)
	if err := access.Grant(ctx, f.d, able, access.Admin, "cli"); err != nil {
		t.Fatal(err)
	}
	secret, err := auth.StartEnrol(ctx, f.d, testTOTP, able, now)
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := f.d.Begin()
	if _, ok, err := auth.ConfirmEnrol(ctx, tx, testTOTP, able, totp.Code(secret, now), now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	tx.Commit()
	ableSession := sessionFor(t, f.d, "officer", "Elder Able", now, true)

	_, body := f.get(t, "/admin/roles")
	contains(t, body, `href="/admin/roles/totp/`+able.String()+`"`)
	code, body := f.get(t, "/admin/roles/totp/"+able.String())
	if code != http.StatusOK {
		t.Fatalf("confirm page: %d", code)
	}
	contains(t, body, "Reset Elder Able's authenticator app?", "the authenticator app and the recovery codes",
		"sign Elder Able out on every device")
	if ok, _ := auth.Enrolled(ctx, f.d, able); !ok {
		t.Fatal("opening the page reset it")
	}
	code, h, _ := f.post(t, "/admin/roles/totp/"+able.String(), url.Values{})
	wantRedirect(t, code, h, "/admin/roles?done=totp-reset")
	if ok, _ := auth.Enrolled(ctx, f.d, able); ok {
		t.Error("still enrolled")
	}
	if _, err := auth.Lookup(ctx, f.d, ableSession, now); err == nil {
		t.Error("still signed in")
	}
	if es, _ := audit.List(ctx, f.d, 1); len(es) != 1 || es[0].Action != auth.ActReset || es[0].Actor != f.adminRef(t) ||
		es[0].Subject != "Elder Able" {
		t.Errorf("audit %+v", es)
	}
	if code, _ := f.get(t, "/admin/roles/totp/officer:99999"); code != http.StatusNotFound {
		t.Errorf("unknown person: %d", code)
	}

	// Resetting his own signs him out here too.
	code, h, _ = f.post(t, "/admin/roles/totp/"+f.adminRef(t), url.Values{})
	wantRedirect(t, code, h, "/signin?done=signed-out")
	if code, _, _ := f.do(t, "GET", "/admin", ""); code != http.StatusSeeOther {
		t.Errorf("still signed in after resetting his own: %d", code)
	}
}

// REC-3: once a departed person's contact details are deleted, the
// pages say so, and he can't be reactivated until a new email is saved.
func TestContactDetailsDeleted(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	able := f.officer(t, "Elder Able")
	path := "/admin/officers/" + itoa(able.ID)
	if _, err := f.d.Exec(`UPDATE officers SET active = 0 WHERE id = ?`, able.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`UPDATE officers SET email = NULL, mobile = NULL,
		contact_deleted_at = '2027-02-05T17:00:00Z' WHERE id = ?`, able.ID); err != nil {
		t.Fatal(err)
	}
	_, body := f.get(t, path)
	contains(t, body, "Contact details", "Deleted Feb 5, 2027, after he left")
	_, body = f.get(t, "/admin/officers?show=inactive")
	contains(t, body, "<em>Deleted</em>")

	code, _, body := f.post(t, path+"/reactivate", nil)
	if code != http.StatusConflict {
		t.Fatalf("reactivate without email: %d", code)
	}
	contains(t, body, "Enter and save a new email address for Elder Able first")
	if f.officer(t, "Elder Able").Active {
		t.Fatal("reactivated without an email")
	}

	ford, err := staff.ByName(ctx, f.d, "Assistant Ford")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`UPDATE staff SET active = 0 WHERE id = ?`, ford.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`UPDATE staff SET email = NULL, contact_deleted_at = '2027-02-05T17:00:00Z' WHERE id = ?`, ford.ID); err != nil {
		t.Fatal(err)
	}
	spath := "/admin/staff/" + itoa(ford.ID)
	_, body = f.get(t, spath)
	contains(t, body, "Deleted Feb 5, 2027, after they left")
	code, _, body = f.post(t, spath+"/reactivate", nil)
	if code != http.StatusConflict {
		t.Fatalf("staff reactivate without email: %d", code)
	}
	contains(t, body, "Enter and save a new email address for Assistant Ford first")
}

// NOT-9, ACC-8: a person whose email is stopped after a bounce or a
// complaint is shown so, and the administrator can resume it (in the
// audit log), only by a form with the session's token.
func TestEmailStoppedPages(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	able := f.officer(t, "Elder Able")
	path := "/admin/officers/" + itoa(able.ID)
	_, body := f.get(t, path)
	if strings.Contains(body, "Resume email") {
		t.Error("Resume email shown while email isn't stopped")
	}
	f.d.Exec(`UPDATE officers SET email_stopped = 'complaint', email_stopped_at = '2027-02-05T17:00:00Z' WHERE id = ?`, able.ID)
	_, body = f.get(t, path)
	contains(t, body, "<strong>Stopped</strong> Feb 5, 2027: a message was marked as spam", "Resume email",
		`action="/admin/officers/`+itoa(able.ID)+`/resume-email"`)
	_, body = f.get(t, "/admin/officers")
	contains(t, body, "(email stopped)")

	code, _, _ := f.post(t, path+"/resume-email", url.Values{"csrf": {"wrong"}})
	if code != http.StatusForbidden || f.officer(t, "Elder Able").EmailStopped == "" {
		t.Fatalf("bad form token: %d", code)
	}
	code, h, _ := f.post(t, path+"/resume-email", nil)
	wantRedirect(t, code, h, path+"?done=email-resumed")
	if f.officer(t, "Elder Able").EmailStopped != "" {
		t.Error("still stopped")
	}
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE action = 'resume email' AND subject_name = 'Elder Able'
		AND detail = 'stopped after a complaint' AND actor LIKE 'staff:%'`); n != 1 {
		t.Errorf("%d audit entries", n)
	}
	// Again: nothing to resume, nothing recorded.
	f.post(t, path+"/resume-email", nil)
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE action = 'resume email'`); n != 1 {
		t.Errorf("%d audit entries after a second resume", n)
	}

	ford, _ := staff.ByName(ctx, f.d, "Assistant Ford")
	f.d.Exec(`UPDATE staff SET email_stopped = 'bounce', email_stopped_at = '2027-02-05T17:00:00Z' WHERE id = ?`, ford.ID)
	spath := "/admin/staff/" + itoa(ford.ID)
	_, body = f.get(t, spath)
	contains(t, body, "the address refused mail (it bounced)", "Nothing is emailed to them")
	code, h, _ = f.post(t, spath+"/resume-email", nil)
	wantRedirect(t, code, h, spath+"?done=email-resumed")
	if x, _ := staff.Get(ctx, f.d, ford.ID); x.EmailStopped != "" {
		t.Error("staff still stopped")
	}
}
