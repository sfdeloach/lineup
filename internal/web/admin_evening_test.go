package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/rotation"
)

// generateJanEvening makes the January 2027 evening draft (Sun Jan 17).
func (f fx) generateJanEvening(t *testing.T) lineup.Service {
	t.Helper()
	ctx := context.Background()
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s, _, err := lineup.GenerateEveningTx(ctx, tx, time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC), "18:00", "2027-01-evening")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fx) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := f.d.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// EVE-1, GEN-5, EVE-11, ACC-5, NFR-2: the Evening screens. Opening them
// changes nothing; a refused entry comes back by field; a saved entry
// picks the draft's elders; the Lineups page names the preacher and the
// deacon assistants' arrangement; a published lineup's entry is locked.
func TestEveningScreens(t *testing.T) {
	f := newFx(t) // now: Dec 24, 2026
	s := f.generateJanEvening(t)
	for _, p := range []string{"/admin/evening", "/admin/evening/2027-01-evening", "/admin/evening/order"} {
		code, body := f.get(t, p)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", p, code)
		}
		contains(t, body, `aria-current="page">Evening`)
	}
	_, body := f.get(t, "/admin/evening")
	contains(t, body, "Sun Jan 17, 2027 at 6:00 pm", "Not entered", "reminded Tue Jan 5", "Thu Jan 7, 9:00 am",
		`href="/admin/evening/2027-01-evening"`)
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	contains(t, body, "<legend>Preacher", "A guest preacher", "<legend>Pastors present", "Pastor Allen",
		"Lakeside transept", "Arranged by the on-duty deacon team")
	if strings.Contains(body, "Elder Able</label>") {
		t.Error("an elder is offered as preacher")
	}
	if f.count(t, `SELECT count(*) FROM evening_entries`) != 0 || f.countAudit(t) != 0 {
		t.Fatal("opening a page changed something")
	}
	for _, p := range []string{"/admin/evening/2027-01-morning", "/admin/evening/nope"} {
		if code, _ := f.get(t, p); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}

	// Refused: no preacher.
	code, _, body := f.post(t, "/admin/evening/2027-01-evening", url.Values{})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("refused: %d", code)
	}
	contains(t, body, "<title>Error: ", `href="#f-preacher"`, "Choose who preaches")

	allen := strconv.FormatInt(f.officer(t, "Pastor Allen").ID, 10)
	brooks := strconv.FormatInt(f.officer(t, "Pastor Brooks").ID, 10)
	code, h, _ := f.post(t, "/admin/evening/2027-01-evening", url.Values{"preacher": {brooks},
		"te-" + allen: {"1"}, "te-" + brooks: {"1"}})
	wantRedirect(t, code, h, "/admin/evening?done=evening-saved")
	e, err := evening.Get(context.Background(), f.d, "2027-01-evening")
	if err != nil || e.PreacherName != "Pastor Brooks" || len(e.TEs) != 2 {
		t.Fatalf("entry = %+v, %v", e, err)
	}
	as, _ := lineup.Assignments(context.Background(), f.d, s.ID)
	if as[0].Position.Code != "LT" || as[0].Name != "Pastor Allen" || as[3].State != lineup.Assigned {
		t.Errorf("draft not picked: %+v", as)
	}
	_, body = f.get(t, "/admin/evening?done=evening-saved")
	contains(t, body, "Preacher and pastors saved", "Pastor Brooks", "Pastor Allen and Pastor Brooks", "1 pastor, 5 elders", "Draft")
	_, body = f.get(t, "/admin")
	contains(t, body, "Preacher: Pastor Brooks", "Deacon assistants: Arranged by the on-duty deacon team",
		"Lakeside transept (LT)")
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	contains(t, body, `value="`+brooks+`" checked`, `name="te-`+allen+`" value="1" checked`)

	// Published: locked.
	if _, err := f.d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	_, body = f.get(t, "/admin/evening/2027-01-evening")
	if strings.Contains(body, `<form method="post" action="/admin/evening/`) {
		t.Error("published entry still has a form")
	}
	code, _, body = f.post(t, "/admin/evening/2027-01-evening", url.Values{"preacher": {"guest"}})
	if code != http.StatusConflict || !strings.Contains(body, "already published") {
		t.Errorf("published: %d", code)
	}
}

// EVE-5, EVE-10, NFR-2: the rotation screen lists the active elders in
// order; a bad place is refused by field; moving a man saves, is logged,
// and the draft is picked again.
func TestRotationScreen(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	if _, err := evening.Save(ctx, f.d, evening.Entry{Occasion: "2027-01-evening", Guest: true}, "admin-ui", now); err != nil {
		t.Fatal(err)
	}
	s := f.generateJanEvening(t)
	ms, _ := rotation.Order(ctx, f.d)
	_, body := f.get(t, "/admin/evening/order")
	contains(t, body, "1. "+ms[0].Name, `type="number"`, "Place for "+ms[0].Name, "Serving, Wayside transept",
		"next evening service Sun Jan 17, 2027")
	if strings.Contains(body, "Pastor Allen") || strings.Contains(body, "Deacon") {
		t.Error("non-elders listed")
	}

	form := url.Values{}
	for _, m := range ms {
		form.Set(rotation.Field(m.OfficerID), strconv.Itoa(m.Place))
	}
	form.Set(rotation.Field(ms[1].OfficerID), "x")
	code, _, body := f.post(t, "/admin/evening/order", form)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("bad place: %d", code)
	}
	contains(t, body, `href="#f-`+rotation.Field(ms[1].OfficerID)+`"`, "Enter a place from 1 to")
	if f.countAudit(t) != 0 {
		t.Fatal("refused order logged")
	}

	form.Set(rotation.Field(ms[1].OfficerID), "2")
	form.Set(rotation.Field(ms[0].OfficerID), strconv.Itoa(len(ms)))
	code, h, _ := f.post(t, "/admin/evening/order", form)
	wantRedirect(t, code, h, "/admin/evening/order?done=rotation-saved")
	got, _ := rotation.Order(ctx, f.d)
	if got[0].OfficerID != ms[1].OfficerID || got[len(got)-1].OfficerID != ms[0].OfficerID {
		t.Errorf("order = %v", rotation.IDs(got))
	}
	if f.countAudit(t) != 1 {
		t.Error("order change not logged")
	}
	as, _ := lineup.Assignments(ctx, f.d, s.ID)
	for _, a := range as {
		if a.OfficerID == ms[0].OfficerID {
			t.Errorf("%s still picked after moving to the back", ms[0].Name)
		}
	}
}
