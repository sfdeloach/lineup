package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/unavail"
)

func (f fx) countUnavail(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.d.QueryRow(`SELECT count(*) FROM unavailability`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// OFF-7, GEN-2, ACC-5, ACC-8, NFR-2: the unavailability screens. Opening
// them changes nothing; a refused entry comes back with its problems by
// field; an entry on a draft is saved at once and its position opens,
// marked on the Lineups page; removing it puts him back.
func TestUnavailabilityScreens(t *testing.T) {
	f := newFx(t)
	able := strconv.FormatInt(f.officer(t, "Elder Able").ID, 10)
	for _, p := range []string{"/admin/unavailability", "/admin/unavailability/new", "/admin/unavailability/new?officer=" + able,
		"/admin/unavailability?officer=" + able} {
		if code, body := f.get(t, p); code != http.StatusOK {
			t.Fatalf("%s: %d", p, code)
		} else {
			contains(t, body, "Unavailability", `aria-current="page"`)
		}
	}
	_, body := f.get(t, "/admin/unavailability/new?officer="+able)
	contains(t, body, `<option value="`+able+`" selected>Elder Able</option>`, "Maundy Thursday counts as evening",
		`type="checkbox"`, "<legend>Services")
	if strings.Contains(body, "Pastor Allen") {
		t.Error("a pastor is offered")
	}
	if f.countUnavail(t) != 0 || f.countAudit(t) != 0 {
		t.Fatal("opening a page changed something")
	}

	code, _, body := f.post(t, "/admin/unavailability", url.Values{"officer": {able}, "from": {"2027-01-03"}, "to": {"2027-01-02"}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("refused: %d", code)
	}
	contains(t, body, "<title>Error: ", `href="#f-to"`, `href="#f-services"`, "Choose at least one service", `aria-invalid="true"`)

	// A draft: saved at once.
	code, h, _ := f.post(t, "/admin/unavailability", url.Values{"officer": {able}, "from": {"2027-01-03"}, "to": {"2027-01-03"},
		"first": {"1"}})
	wantRedirect(t, code, h, "/admin/unavailability?officer="+able+"&done=unavail-added")
	if a := f.at(t, 0, "L1"); a.State != lineup.Open {
		t.Errorf("L1 = %+v", a)
	}
	_, body = f.get(t, "/admin")
	contains(t, body, "(Elder Able unavailable)")
	_, body = f.get(t, "/admin/unavailability?done=unavail-added")
	contains(t, body, "Sun Jan 3, 2027", "1st service", "Unavailability added.")
	_, body = f.get(t, "/admin/officers/"+able)
	contains(t, body, "<h2 id=\"unavailable-title\">Unavailability</h2>", "Sun Jan 3, 2027: 1st service",
		"Add unavailability for Elder Able")

	list, _ := unavail.List(context.Background(), f.d, 0, "2026-12-24")
	code, h, _ = f.post(t, "/admin/unavailability/"+strconv.FormatInt(list[0].ID, 10)+"/remove",
		url.Values{"back": {"/admin/officers/" + able}})
	wantRedirect(t, code, h, "/admin/officers/"+able+"?done=unavail-removed")
	if a := f.at(t, 0, "L1"); a.State != lineup.Assigned || a.Name != "Elder Able" {
		t.Errorf("L1 after removal = %+v", a)
	}
	// Only the officer's own page is a place to go back to.
	code, _, _ = f.post(t, "/admin/unavailability/"+strconv.FormatInt(list[0].ID, 10)+"/remove", url.Values{})
	if code != http.StatusNotFound {
		t.Errorf("removing twice: %d", code)
	}
	if f.countAudit(t) != 2 {
		t.Errorf("%d audit entries", f.countAudit(t))
	}
}

// OFF-8: an entry that would release a published position shows what
// will happen, changing nothing; posting it again with confirm does it.
func TestUnavailabilityConfirm(t *testing.T) {
	f := newFx(t)
	if _, err := f.d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	baker := strconv.FormatInt(f.officer(t, "Deacon Baker").ID, 10)
	form := url.Values{"officer": {baker}, "from": {"2027-01-03"}, "to": {"2027-01-03"}, "first": {"1"}, "second": {"1"}}
	code, _, body := f.post(t, "/admin/unavailability", form)
	if code != http.StatusOK {
		t.Fatalf("confirm page: %d", code)
	}
	contains(t, body, "Confirm the unavailability", "Nothing has changed yet", "Release W7", "offered to others at once",
		`name="confirm" value="1"`, `name="first" value="1"`, `name="officer" value="`+baker+`"`)
	if f.countUnavail(t) != 0 || f.countAudit(t) != 0 || f.at(t, 0, "W7").State != lineup.Assigned {
		t.Fatal("the confirmation page changed something")
	}
	form.Set("confirm", "1")
	code, h, _ := f.post(t, "/admin/unavailability", form)
	wantRedirect(t, code, h, "/admin/unavailability?officer="+baker+"&done=unavail-added")
	if a := f.at(t, 0, "W7"); a.State != lineup.Open {
		t.Errorf("W7 = %+v", a)
	}
}

// OFF-7: a man marked unavailable who uses an earlier claim link is told
// why, in plain words.
func TestClaimWhileUnavailable(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	tok := f.claimLink(t, f.at(t, 1, "W10"), "Deacon Norris", deadline)
	if _, err := unavail.Add(context.Background(), f.d, unavail.Entry{OfficerID: f.officerID(t, "Deacon Norris"),
		From: "2027-01-03", To: "2027-01-03", Second: true}, "test", "2026-12-24", now); err != nil {
		t.Fatal(err)
	}
	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusConflict {
		t.Errorf("status %d", code)
	}
	want(t, body, "You&#39;re marked unavailable", "reply to your email")
	if f.at(t, 1, "W10").State != lineup.Open {
		t.Error("claimed while unavailable")
	}
}
