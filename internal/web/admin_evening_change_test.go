package web_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/web"
)

// publishedJanEvening enters the January evening with a guest preacher
// and Pastor Allen, and publishes it.
func (f fx) publishedJanEvening(t *testing.T) lineup.Service {
	t.Helper()
	ctx := context.Background()
	allen := f.officer(t, "Pastor Allen")
	if _, err := evening.Save(ctx, f.d, evening.Entry{Occasion: "2027-01-evening", Guest: true,
		TEs: []evening.TE{{ID: allen.ID}}}, "admin-ui", now); err != nil {
		t.Fatal(err)
	}
	s := f.generateJanEvening(t)
	tx, _ := f.d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := flow.PublishService(ctx, tx, s, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s.Status = lineup.Published
	return s
}

func (f fx) codes(t *testing.T, s lineup.Service) map[string]lineup.Assignment {
	t.Helper()
	as, _ := lineup.Assignments(context.Background(), f.d, s.ID)
	m := map[string]lineup.Assignment{}
	for _, a := range as {
		m[a.Position.Code] = a
	}
	return m
}

// EVE-1, EVE-7, ACC-5, NFR-2: changing a published evening's pastors
// answers with a confirmation that says who is dropped and emailed, and
// changes nothing; confirming makes the change.
func TestEveningPublishedChangeScreens(t *testing.T) {
	f := newFx(t)
	s := f.publishedJanEvening(t)
	allen, brooks := f.officer(t, "Pastor Allen"), f.officer(t, "Pastor Brooks")
	ls := f.codes(t, s)["LS"]
	outbox := f.count(t, `SELECT count(*) FROM outbox`)
	form := url.Values{"preacher": {"guest"}, "te-" + strconv.FormatInt(allen.ID, 10): {"1"},
		"te-" + strconv.FormatInt(brooks.ID, 10): {"1"}}
	code, _, body := f.post(t, "/admin/evening/2027-01-evening", form)
	if code != http.StatusOK {
		t.Fatalf("confirm page: %d", code)
	}
	contains(t, body, "Confirm the change", "Nothing has changed yet", "Lakeside side (LS): Pastor Brooks serves. "+ls.Name+" is no longer needed",
		`name="confirm" value="1"`, `name="te-`+strconv.FormatInt(brooks.ID, 10)+`" value="1"`)
	if f.codes(t, s)["LS"].OfficerID != ls.OfficerID || f.count(t, `SELECT count(*) FROM outbox`) != outbox {
		t.Fatal("the confirmation page changed something")
	}
	form.Set("confirm", "1")
	code, h, _ := f.post(t, "/admin/evening/2027-01-evening", form)
	wantRedirect(t, code, h, "/admin/evening/2027-01-evening?done=evening-changed")
	if a := f.codes(t, s)["LS"]; a.OfficerID != brooks.ID {
		t.Errorf("LS = %+v", a)
	}
	_, body = f.get(t, "/admin/evening/2027-01-evening?done=evening-changed")
	contains(t, body, "the men affected are being emailed")
}

// EVE-9: with four pastors serving the form asks which doesn't serve;
// the choice is saved and moves pastors only, with no confirming.
func TestEveningStandsDownScreen(t *testing.T) {
	f := newFx(t)
	s := f.publishedJanEvening(t)
	form := url.Values{"preacher": {"guest"}}
	for _, n := range []string{"Pastor Allen", "Pastor Brooks", "Pastor Carter", "Pastor Dixon"} {
		form.Set("te-"+strconv.FormatInt(f.officer(t, n).ID, 10), "1")
	}
	code, _, body := f.post(t, "/admin/evening/2027-01-evening", form)
	if code != http.StatusOK || !strings.Contains(body, "Confirm the change") {
		t.Fatalf("four pastors: %d", code)
	}
	form.Set("confirm", "1")
	code, h, _ := f.post(t, "/admin/evening/2027-01-evening", form)
	wantRedirect(t, code, h, "/admin/evening/2027-01-evening?done=evening-changed")
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	contains(t, body, "<legend>Which pastor doesn&#39;t serve?", "the last by name doesn&#39;t serve")
	form = url.Values{"preacher": {"guest"}, "stands_down": {strconv.FormatInt(f.officer(t, "Pastor Allen").ID, 10)}}
	for _, n := range []string{"Pastor Allen", "Pastor Brooks", "Pastor Carter", "Pastor Dixon"} {
		form.Set("te-"+strconv.FormatInt(f.officer(t, n).ID, 10), "1")
	}
	code, h, _ = f.post(t, "/admin/evening/2027-01-evening", form)
	wantRedirect(t, code, h, "/admin/evening?done=evening-saved")
	if m := f.codes(t, s); m["LT"].Name != "Pastor Brooks" || m["LC"].Name != "Pastor Dixon" {
		t.Errorf("after Allen stands down: %s, %s", m["LT"].Name, m["LC"].Name)
	}
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	contains(t, body, `value="`+strconv.FormatInt(f.officer(t, "Pastor Allen").ID, 10)+`" checked`)
}

// EVE-12, NFR-2: an open position of a published evening has a "Place
// a deacon" form; a missing or wrong choice is refused by field; a deacon
// is placed, marked on the page, and not offered elders' choices.
func TestEveningDeaconScreen(t *testing.T) {
	f := newFx(t)
	s := f.publishedJanEvening(t)
	_, body := f.get(t, "/admin/evening/2027-01-evening")
	if strings.Contains(body, "Place a deacon") {
		t.Error("a full lineup offers deacon forms")
	}
	ws := f.codes(t, s)["WS"]
	ctx := context.Background()
	tx, _ := f.d.BeginTx(ctx, nil)
	lineup.Release(ctx, tx, ws.ID, ws.OfficerID, "test")
	tx.Commit()
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	field := "deacon-" + strconv.FormatInt(ws.ID, 10)
	contains(t, body, "Place a deacon", `id="f-`+field+`"`, "Deacon Cole", "Place him in Wayside side")
	if strings.Contains(body, `<option value="`+strconv.FormatInt(f.officer(t, "Elder Able").ID, 10)+`">`) {
		t.Error("an elder is offered as a deacon")
	}
	aid := strconv.FormatInt(ws.ID, 10)
	code, _, body := f.post(t, "/admin/evening/2027-01-evening/deacon", url.Values{"assignment": {aid}})
	if code != http.StatusUnprocessableEntity {
		t.Errorf("no choice: %d", code)
	}
	contains(t, body, "Error:</strong> Choose a deacon from the list")
	elder := strconv.FormatInt(f.officer(t, "Elder Able").ID, 10)
	if code, _, _ := f.post(t, "/admin/evening/2027-01-evening/deacon", url.Values{"assignment": {aid}, "deacon": {elder}}); code != http.StatusUnprocessableEntity {
		t.Errorf("an elder: %d", code)
	}
	cole := f.officer(t, "Deacon Cole")
	code, h, _ := f.post(t, "/admin/evening/2027-01-evening/deacon", url.Values{"assignment": {aid}, "deacon": {strconv.FormatInt(cole.ID, 10)}})
	wantRedirect(t, code, h, "/admin/evening/2027-01-evening?done=deacon-placed")
	_, body = f.get(t, "/admin/evening/2027-01-evening?done=deacon-placed")
	contains(t, body, "Deacon Cole (deacon)", "Deacon placed")
	_, body = f.get(t, "/admin")
	contains(t, body, "Deacon Cole (deacon)")
	if code, _, _ := f.post(t, "/admin/evening/2027-01-evening/deacon", url.Values{"assignment": {aid}, "deacon": {strconv.FormatInt(cole.ID, 10)}}); code != http.StatusConflict {
		t.Errorf("filled: %d, want 409", code)
	}
	if code, _, _ := f.post(t, "/admin/evening/2027-01-evening/deacon", url.Values{"assignment": {"999999"}, "deacon": {"1"}}); code != http.StatusNotFound {
		t.Errorf("unknown position: %d, want 404", code)
	}
}

// EVE-1: once the service has started, the entry can't change.
func TestEveningStartedScreen(t *testing.T) {
	f := newFx(t)
	f.publishedJanEvening(t)
	at := time.Date(2027, 1, 17, 23, 30, 0, 0, time.UTC)
	started := &web.Server{TOTP: testTOTP, DB: f.d, Now: func() time.Time { return at },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	g := fx{d: f.d, h: started.Handler(), cookie: adminSession(t, f.d, at)}
	_, body := g.get(t, "/admin/evening/2027-01-evening")
	if strings.Contains(body, `<form method="post" action="/admin/evening`) {
		t.Error("a started service has a form")
	}
	contains(t, body, "The service has started")
	code, _, body := g.post(t, "/admin/evening/2027-01-evening", url.Values{"preacher": {"guest"}})
	if code != http.StatusConflict || !strings.Contains(body, "has started") {
		t.Errorf("started: %d", code)
	}
}
