package web_test

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/standby"
)

// The lineup pages (CRC-9, STB-1, STB-2, ACC-2, ACC-5, ACC-7): the
// fixture is published, served at now (before the deadline). W10 of the
// 11:00 is vacant in the seed.

func lineupPath(f fx, svc int) string { return "/lineup/" + strconv.FormatInt(f.ss[svc].ID, 10) }

func (f fx) position(t *testing.T, svc int, code string) lineup.Assignment {
	t.Helper()
	as, err := lineup.Assignments(context.Background(), f.d, f.ss[svc].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if a.Position.Code == code {
			return a
		}
	}
	t.Fatalf("no %s", code)
	return lineup.Assignment{}
}

func (f fx) outboxKind(t *testing.T, kind string) []outbox.Item {
	t.Helper()
	its, err := outbox.List(context.Background(), f.d)
	if err != nil {
		t.Fatal(err)
	}
	var out []outbox.Item
	for _, it := range its {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	return out
}

var reClaimHref = regexp.MustCompile(`href="(/lineup/\d+/positions/\d+/claim)"`)

// reNumber finds anything that looks like a phone number.
var reNumber = regexp.MustCompile(`\(\d{3}\) \d{3}-\d{4}|\+1\d{10}`)

// namesOnly checks a page shows no contact details (ACC-7).
func namesOnly(t *testing.T, page, body string) {
	t.Helper()
	if strings.Contains(body, "tel:") || strings.Contains(body, "sms:") || strings.Contains(body, "@") || reNumber.MatchString(body) {
		t.Errorf("%s shows contact details", page)
	}
}

// Everyone who may view lineups sees the list and each published
// lineup, names only; Claim and standby appear only for an eligible
// officer (CRC-9, STB-1).
func TestLineupPages(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	f.d.Exec(`UPDATE officers SET mobile = '+14075550101'`)
	w10 := f.position(t, 1, "W10")

	norris := as(t, f, "officer", "Deacon Norris", now, false)
	rec := norris.req(t, "GET", "/lineup", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d", rec.Code)
	}
	contains(t, rec.Body.String(), "Morning, service 1", "Morning, service 2", lineupPath(f, 0), lineupPath(f, 1), "1 open")
	namesOnly(t, "list", rec.Body.String())

	rec = norris.req(t, "GET", lineupPath(f, 1), nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("lineup: %d", rec.Code)
	}
	contains(t, body, "Elder Able", "/guide/L1", "Standby, 0 of 3", "Stand by for this service",
		lineupPath(f, 1)+"/positions/"+strconv.FormatInt(w10.ID, 10)+"/claim")
	namesOnly(t, "lineup", body)

	// Elder Able serves in it: his row says so, and there's no Claim or
	// standby for him.
	able := as(t, f, "officer", "Elder Able", now, false)
	body = able.req(t, "GET", lineupPath(f, 1), nil).Body.String()
	contains(t, body, "(you)")
	if reClaimHref.MatchString(body) || strings.Contains(body, "Stand by for this service") {
		t.Error("an officer already serving is offered Claim or standby")
	}
	for _, who := range []struct{ kind, name string }{{"officer", "Pastor Allen"}, {"staff", "Assistant Ford"}, {"staff", "Admin Avery"}} {
		b := as(t, f, who.kind, who.name, now, false)
		rec := b.req(t, "GET", lineupPath(f, 1), nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", who.name, rec.Code)
		}
		if reClaimHref.MatchString(body) || strings.Contains(body, `method="post" action="/lineup`) {
			t.Errorf("%s is offered Claim or standby", who.name)
		}
		namesOnly(t, who.name, body)
	}
}

// Drafts are never shown; started services leave the list (ACC-5: and
// opening a page changes nothing).
func TestLineupHidesDraftsAndStarted(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	f.d.Exec(`UPDATE services SET status = 'draft' WHERE id = ?`, f.ss[0].ID)
	b := as(t, f, "officer", "Deacon Norris", now, false)
	body := b.req(t, "GET", "/lineup", nil).Body.String()
	if strings.Contains(body, lineupPath(f, 0)+`"`) {
		t.Error("a draft is listed")
	}
	if rec := b.req(t, "GET", lineupPath(f, 0), nil); rec.Code != http.StatusNotFound {
		t.Errorf("draft lineup: %d, want 404", rec.Code)
	}
	starts, _ := f.ss[1].StartsAt()
	late := dayAt(t, f, starts.Add(time.Minute))
	b = as(t, late, "officer", "Deacon Norris", starts, false)
	body = b.req(t, "GET", "/lineup", nil).Body.String()
	if strings.Contains(body, lineupPath(f, 1)+`"`) {
		t.Error("a started service is listed")
	}
	contains(t, body, "No lineups are published right now")
}

// ACC-2, EVE-12: a deacon sees an evening service only while he serves
// in it or leads it.
func TestLineupDeaconEvening(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	f.d.Exec(`UPDATE services SET format = 'evening' WHERE id = ?`, f.ss[1].ID)
	b := as(t, f, "officer", "Deacon Norris", now, false)
	if rec := b.req(t, "GET", lineupPath(f, 1), nil); rec.Code != http.StatusForbidden {
		t.Errorf("deacon on an evening service: %d, want 403", rec.Code)
	}
	if body := b.req(t, "GET", "/lineup", nil).Body.String(); strings.Contains(body, lineupPath(f, 1)+`"`) {
		t.Error("the evening service is listed for a deacon")
	}
	f.d.Exec(`UPDATE services SET start_time = '18:00' WHERE id = ?`, f.ss[1].ID)
	elder := as(t, f, "officer", "Elder Able", now, false)
	list := elder.req(t, "GET", "/lineup", nil).Body.String()
	if m, e := strings.Index(list, "Morning, service 1"), strings.Index(list, "Evening service"); m < 0 || e < m {
		t.Error("the evening service isn't listed after the morning one")
	}
	body := elder.req(t, "GET", lineupPath(f, 1), nil).Body.String()
	contains(t, body, "Arranged by the on-duty deacon team")
	if reClaimHref.MatchString(body) {
		t.Error("Claim on an evening position (CRC-4: offers only)")
	}
	w10 := f.position(t, 1, "W10")
	f.d.Exec(`UPDATE assignments SET officer_id = (SELECT id FROM officers WHERE name = 'Deacon Norris'), state = 'assigned' WHERE id = ?`, w10.ID)
	if rec := b.req(t, "GET", lineupPath(f, 1), nil); rec.Code != http.StatusOK {
		t.Errorf("deacon placed in the evening service: %d, want 200", rec.Code)
	}
}

// CRC-9, CRC-2: a claim is 2 taps from the lineup page: Claim, then
// "Yes, I'll take it". Opening the claim page changes nothing (ACC-5).
// A second claimer sees "filled", without a name, and can stand by
// instead (CRC-8).
func TestLineupClaim(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	w10 := f.position(t, 1, "W10")
	norris := as(t, f, "officer", "Deacon Norris", now, false)
	oakley := as(t, f, "officer", "Deacon Oakley", now, false)

	m := reClaimHref.FindStringSubmatch(norris.req(t, "GET", lineupPath(f, 1), nil).Body.String())
	if m == nil {
		t.Fatal("no Claim link")
	}
	claimPage := html.UnescapeString(m[1])
	if want := "/positions/" + strconv.FormatInt(w10.ID, 10) + "/claim"; !strings.HasSuffix(claimPage, want) {
		t.Fatalf("Claim link %s, want W10's", claimPage)
	}
	taps := 1
	rec := norris.req(t, "GET", claimPage, nil)
	contains(t, rec.Body.String(), "Take this open position", "Yes, I'll take it", "W10")
	if got := f.position(t, 1, "W10"); got.State != lineup.Open {
		t.Fatalf("opening the claim page changed it: %+v", got)
	}
	// Oakley opens the same page before Norris presses the button.
	oakPage := oakley.req(t, "GET", claimPage, nil).Body.String()

	// Without the form token, nothing happens.
	if rec := norris.req(t, "POST", claimPage, url.Values{"csrf": {"wrong"}}); rec.Code != http.StatusForbidden {
		t.Errorf("no form token: %d, want 403", rec.Code)
	}
	action, form := tapForm(t, rec.Body.String(), "Yes, I'll take it")
	taps++
	rec = norris.req(t, "POST", action, form)
	want := lineupPath(f, 1) + "?done=claimed"
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Fatalf("claim: %d to %q, want 303 to %q", rec.Code, rec.Header().Get("Location"), want)
	}
	if taps != 2 {
		t.Errorf("%d taps, want 2", taps)
	}
	got := f.position(t, 1, "W10")
	if got.State != lineup.Confirmed || got.Name != "Deacon Norris" {
		t.Errorf("after claim: %+v", got)
	}
	if n := len(f.outboxKind(t, notice.KindClaimed)); n != 1 {
		t.Errorf("%d claimed emails, want 1", n)
	}
	body := norris.req(t, "GET", noFragment(want), nil).Body.String()
	contains(t, body, "the position is yours", "(you)")

	// Oakley presses the button on the page he opened.
	action, form = tapForm(t, oakPage, "Yes, I'll take it")
	rec = oakley.req(t, "POST", action, form)
	body = rec.Body.String()
	contains(t, body, "This position has been filled", "Stand by for this service")
	if strings.Contains(body, "Deacon Norris") {
		t.Error("the filled page names the man who claimed it")
	}
	action, form = tapForm(t, body, "Stand by for this service")
	rec = oakley.req(t, "POST", action, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("standby instead: %d", rec.Code)
	}
	if on, _ := standby.On(context.Background(), f.d, f.ss[1].ID, f.officerID(t, "Deacon Oakley")); !on {
		t.Error("Oakley isn't on standby")
	}
	// And opening the claim page again just says it's filled.
	contains(t, oakley.req(t, "GET", claimPage, nil).Body.String(), "This position has been filled")
}

// Claims close at the deadline (REC-1): no Claim button, and a claim
// posted anyway is refused.
func TestLineupClaimAfterDeadline(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	w10 := f.position(t, 1, "W10")
	at := time.Date(2027, 1, 1, 18, 0, 0, 0, lineup.Zone)
	g := dayAt(t, f, at)
	b := as(t, g, "officer", "Deacon Norris", at, false)
	body := b.req(t, "GET", lineupPath(f, 1), nil).Body.String()
	contains(t, body, "this lineup is final")
	if reClaimHref.MatchString(body) {
		t.Error("Claim shown after the deadline")
	}
	path := lineupPath(f, 1) + "/positions/" + strconv.FormatInt(w10.ID, 10) + "/claim"
	rec := b.req(t, "POST", path, url.Values{})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Claims have closed") {
		t.Errorf("late claim: %d", rec.Code)
	}
	if got := f.position(t, 1, "W10"); got.State != lineup.Open {
		t.Errorf("late claim changed it: %+v", got)
	}
}

// STB-1, STB-2: stand by, and withdraw, with one button each; a viewer
// can't.
func TestLineupStandby(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	b := as(t, f, "officer", "Deacon Norris", now, false)
	action, form := tapForm(t, b.req(t, "GET", lineupPath(f, 1), nil).Body.String(), "Stand by for this service")
	rec := b.req(t, "POST", action, form)
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "?done=standby-joined#standby") {
		t.Fatalf("join: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if n := len(f.outboxKind(t, notice.KindStandbyJoined)); n != 1 {
		t.Errorf("%d joined emails, want 1", n)
	}
	body := b.req(t, "GET", noFragment(rec.Header().Get("Location")), nil).Body.String()
	contains(t, body, "you&#39;re on standby", "Standby, 1 of 3", "Deacon Norris", "Withdraw from standby")
	action, form = tapForm(t, body, "Withdraw from standby")
	rec = b.req(t, "POST", action, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("withdraw: %d", rec.Code)
	}
	if on, _ := standby.On(context.Background(), f.d, f.ss[1].ID, f.officerID(t, "Deacon Norris")); on {
		t.Error("still on standby")
	}
	v := as(t, f, "staff", "Assistant Ford", now, false)
	if rec := v.req(t, "POST", lineupPath(f, 1)+"/standby", url.Values{}); rec.Code != http.StatusForbidden {
		t.Errorf("viewer standby: %d, want 403", rec.Code)
	}
}

// noFragment is a URL as a browser requests it.
func noFragment(u string) string {
	before, _, _ := strings.Cut(u, "#")
	return before
}
