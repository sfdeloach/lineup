package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) outboxKinds(t *testing.T) []string {
	t.Helper()
	rows, err := f.d.Query(`SELECT kind FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out = append(out, k)
	}
	return out
}

// GEN-6, CRC-12, ACC-5, NFR-2: the service and position pages; GET
// changes nothing; removing in a published lineup is confirmed first;
// the history shows each change and who made it.
func TestOverrideScreens(t *testing.T) {
	f := newFx(t)
	f.d.Exec(`UPDATE services SET status = 'published'`)
	sid := itoa(f.ss[0].ID)
	w7 := f.at(t, 0, "W7")
	pos := "/admin/positions/" + itoa(w7.ID)

	code, body := f.get(t, "/admin/services/"+sid)
	if code != http.StatusOK {
		t.Fatalf("service page: %d", code)
	}
	contains(t, body, `href="`+pos+`"`, "Standby (0 of 2 wanted)")
	code, body = f.get(t, pos)
	if code != http.StatusOK {
		t.Fatalf("position page: %d", code)
	}
	contains(t, body, w7.Name, "Replace "+w7.Name+" with", "Mark "+w7.Name+" confirmed", "Remove "+w7.Name, "History", "Created with")
	if strings.Contains(body, "Pastor Allen") {
		t.Error("a pastor offered for a morning position")
	}
	if code, _ := f.get(t, "/admin/positions/99999"); code != http.StatusNotFound {
		t.Errorf("unknown position: %d", code)
	}

	// Remove: confirmation first, nothing changed or sent.
	code, _, body = f.post(t, pos+"/remove", url.Values{})
	if code != http.StatusOK {
		t.Fatalf("remove: %d", code)
	}
	contains(t, body, "Confirm the change", "is removed and emailed", "offered to standby", `name="confirm" value="1"`)
	if a := f.at(t, 0, "W7"); a.OfficerID != w7.OfficerID || len(f.outboxKinds(t)) != 0 {
		t.Fatal("changed before confirming")
	}
	code, h, _ := f.post(t, pos+"/remove", url.Values{"confirm": {"1"}})
	wantRedirect(t, code, h, pos+"?done=removed")
	if a := f.at(t, 0, "W7"); a.State != lineup.Open {
		t.Errorf("W7 = %+v", a)
	}

	// Place: refused without a choice (422), then done at once.
	code, _, body = f.post(t, pos+"/place", url.Values{"officer": {""}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Choose an officer from the list.") {
		t.Errorf("empty place: %d", code)
	}
	code, _, body = f.post(t, pos+"/place", url.Values{"officer": {itoa(f.officer(t, "Pastor Allen").ID)}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "only an active elder or deacon") {
		t.Errorf("pastor placed: %d", code)
	}
	norris := f.officer(t, "Deacon Norris")
	code, h, _ = f.post(t, pos+"/place", url.Values{"officer": {itoa(norris.ID)}})
	wantRedirect(t, code, h, pos+"?done=placed")
	code, _, body = f.post(t, pos+"/place", url.Values{"officer": {itoa(f.officer(t, "Deacon Reed").ID)}})
	if code != http.StatusConflict || !strings.Contains(body, "has been filled") {
		t.Errorf("filled: %d", code)
	}

	// Mark confirmed, then the history names each change and actor.
	code, h, _ = f.post(t, pos+"/confirm", url.Values{})
	wantRedirect(t, code, h, pos+"?done=confirmed-for")
	_, body = f.get(t, pos+"?done=confirmed-for")
	contains(t, body, "Marked confirmed.", w7.Name+" left it", "Deacon Norris took it (unconfirmed)",
		"Deacon Norris confirmed", "Administrator (this computer)")
	// Removed, then offered to the deacons (nobody on standby), then
	// Norris's position.
	if got := f.outboxKinds(t); got[0] != "removed" || got[1] != "offer" || got[len(got)-1] != "assigned" {
		t.Errorf("outbox = %v", got)
	}
}

// GEN-6: a replacement in a published lineup is confirmed first, then
// takes the position.
func TestReplaceScreen(t *testing.T) {
	f := newFx(t)
	f.d.Exec(`UPDATE services SET status = 'published'`)
	l3 := f.at(t, 0, "L3")
	pos := "/admin/positions/" + itoa(l3.ID)
	norris := f.officer(t, "Deacon Norris")
	code, _, body := f.post(t, pos+"/replace", url.Values{"officer": {itoa(norris.ID)}})
	if code != http.StatusOK {
		t.Fatalf("replace: %d", code)
	}
	contains(t, body, "Deacon Norris is placed", `name="officer" value="`+itoa(norris.ID)+`"`)
	code, h, _ := f.post(t, pos+"/replace", url.Values{"officer": {itoa(norris.ID)}, "confirm": {"1"}})
	wantRedirect(t, code, h, pos+"?done=replaced")
	if a := f.at(t, 0, "L3"); a.OfficerID != norris.ID {
		t.Errorf("L3 = %+v", a)
	}
}

// GEN-6: a draft is changed at once, telling nobody.
func TestDraftOverrideScreen(t *testing.T) {
	f := newFx(t)
	w7 := f.at(t, 0, "W7")
	pos := "/admin/positions/" + itoa(w7.ID)
	_, body := f.get(t, pos)
	if strings.Contains(body, "Mark "+w7.Name+" confirmed") {
		t.Error("draft offers to mark confirmed")
	}
	code, h, _ := f.post(t, pos+"/remove", url.Values{})
	wantRedirect(t, code, h, pos+"?done=removed")
	if len(f.outboxKinds(t)) != 0 {
		t.Error("a draft change sent something")
	}
}

// STB-7: a standby man is moved into an open position in one action.
func TestMoveFromStandbyScreen(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.d.Exec(`UPDATE services SET status = 'published'`)
	sid := itoa(f.ss[0].ID)
	w7 := f.at(t, 0, "W7")
	f.d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL WHERE id = ?`, w7.ID)
	lane := f.officer(t, "Deacon Lane")
	tx, _ := f.d.BeginTx(ctx, nil)
	if err := standby.Join(ctx, tx, f.ss[0].ID, lane.ID, now); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	_, body := f.get(t, "/admin/services/"+sid)
	contains(t, body, "Move Deacon Lane into", "Move Deacon Lane</button>")
	code, _, body := f.post(t, "/admin/services/"+sid+"/move", url.Values{"officer": {itoa(lane.ID)}, "assignment": {""}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Choose an open position") {
		t.Errorf("no position: %d", code)
	}
	code, h, _ := f.post(t, "/admin/services/"+sid+"/move", url.Values{"officer": {itoa(lane.ID)}, "assignment": {itoa(w7.ID)}})
	wantRedirect(t, code, h, "/admin/services/"+sid+"?done=moved")
	if a := f.at(t, 0, "W7"); a.OfficerID != lane.ID || a.State != lineup.Assigned {
		t.Errorf("W7 = %+v", a)
	}
	if on, _ := standby.On(ctx, f.d, f.ss[0].ID, lane.ID); on {
		t.Error("still on standby")
	}
}

// GEN-6: an evening draft and a pastor's spot can't be changed by hand;
// once the service starts, nothing can.
func TestOverrideLocks(t *testing.T) {
	f := newFx(t)
	s := f.publishedJanEvening(t)
	lt := f.codes(t, s)["LT"]
	_, body := f.get(t, "/admin/positions/"+itoa(lt.ID))
	contains(t, body, "A pastor's position is changed on the")
	_, body = f.get(t, "/admin/services/"+itoa(s.ID))
	contains(t, body, "On the Evening screen")
	f.d.Exec(`UPDATE services SET date = '2026-12-20' WHERE id = ?`, f.ss[0].ID) // before now: started
	w7 := f.at(t, 0, "W7")
	_, body = f.get(t, "/admin/positions/"+itoa(w7.ID))
	contains(t, body, "has started")
	code, _, _ := f.post(t, "/admin/positions/"+itoa(w7.ID)+"/remove", url.Values{"confirm": {"1"}})
	if code != http.StatusConflict {
		t.Errorf("remove after start: %d", code)
	}
}

// STB-7: a man placed from standby, unconfirmed, who opens his old claim
// link is told the position is his and asked to confirm it, not told he
// has confirmed.
func TestClaimLinkAfterPlacement(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.d.Exec(`UPDATE services SET status = 'published'`)
	w7 := f.at(t, 0, "W7")
	lane := f.officer(t, "Deacon Lane")
	f.d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL WHERE id = ?`, w7.ID)
	tok, err := token.New(ctx, f.d, w7.ID, lane.ID, token.Claim, now.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pos := "/admin/positions/" + itoa(w7.ID)
	code, h, _ := f.post(t, pos+"/place", url.Values{"officer": {itoa(lane.ID)}})
	wantRedirect(t, code, h, pos+"?done=placed")
	_, _, body := f.do(t, "GET", "/a/"+tok, "127.0.0.1:50000")
	contains(t, body, "the administrator has placed you in it", "Please confirm it")
	if strings.Contains(body, "you&#39;re confirmed") {
		t.Error("told he has confirmed")
	}
}
