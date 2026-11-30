package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) publish(t *testing.T) {
	t.Helper()
	if _, err := f.d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
}

func (f fx) officerID(t *testing.T, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func (f fx) standbyLink(t *testing.T, svc int, name, action string) string {
	t.Helper()
	s, err := token.NewForService(context.Background(), f.d, f.ss[svc].ID, f.officerID(t, name), action, later)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fx) onStandby(t *testing.T, svc int, name string) bool {
	t.Helper()
	on, err := standby.On(context.Background(), f.d, f.ss[svc].ID, f.officerID(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return on
}

// STB-1, ACC-5: opening a sign-up link changes nothing; pressing its one
// button puts him on standby and queues his confirmation (STB-2).
func TestStandbyJoinPage(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	tok := f.standbyLink(t, 0, "Deacon Norris", token.StandbyJoin)

	code, _, body := f.do(t, "GET", "/a/"+tok, "")
	if code != http.StatusOK {
		t.Fatalf("GET: status %d", code)
	}
	want(t, body, "Stand by for this service", "Deacon Norris", "Sunday, January 3, 2027, 9:30 am (1st service)",
		`<form method="post" action="/a/`+tok+`">`, "Yes, I&#39;ll stand by", "Nothing has changed yet")
	if strings.Contains(body, "Trays") || strings.Contains(body, "Position") {
		t.Error("standby page shows a position")
	}
	if f.onStandby(t, 0, "Deacon Norris") {
		t.Fatal("on standby after only opening the link")
	}

	code, _, body = f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusOK {
		t.Fatalf("POST: status %d: %s", code, body)
	}
	want(t, body, "Thank you, you&#39;re on standby", "link to withdraw")
	if !f.onStandby(t, 0, "Deacon Norris") {
		t.Error("not on standby after pressing the button")
	}
	its, _ := outbox.List(context.Background(), f.d)
	if len(its) != 1 || its[0].Kind != notice.KindStandbyJoined {
		t.Errorf("outbox %+v, want the standby confirmation", its)
	}

	for _, method := range []string{"POST", "GET"} {
		_, _, body = f.do(t, method, "/a/"+tok, "")
		want(t, body, "Already done", "You&#39;re on standby for this service")
	}
}

// STB-3: once the list is full a further volunteer is told so, and his
// link stays unused in case a place opens.
func TestStandbyFull(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	for _, n := range []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker"} {
		if code, _, body := f.do(t, "POST", "/a/"+f.standbyLink(t, 0, n, token.StandbyJoin), ""); code != http.StatusOK {
			t.Fatalf("%s: %d %s", n, code, body)
		}
	}
	tok := f.standbyLink(t, 0, "Deacon Quinn", token.StandbyJoin)
	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusConflict {
		t.Errorf("status %d, want 409", code)
	}
	want(t, body, "Standby is full")
	if _, err := token.Lookup(context.Background(), f.d, tok, now); err != nil {
		t.Errorf("link after a full list: %v, want unused", err)
	}

	// A place opens; the same link now works.
	if err := standby.Withdraw(context.Background(), f.d, f.ss[0].ID, f.officerID(t, "Deacon Oakley")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.do(t, "POST", "/a/"+tok, ""); code != http.StatusOK || !f.onStandby(t, 0, "Deacon Quinn") {
		t.Errorf("after a place opened: status %d", code)
	}
}

// STB-1: a man already serving in the service can't also stand by.
func TestStandbyRefusesManServing(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	code, _, body := f.do(t, "POST", "/a/"+f.standbyLink(t, 0, "Elder Able", token.StandbyJoin), "")
	if code != http.StatusConflict {
		t.Errorf("status %d, want 409", code)
	}
	want(t, body, "You&#39;re serving in this service")
}

// STB-2: a volunteer withdraws with the link in his confirmation.
func TestStandbyWithdrawPage(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	f.do(t, "POST", "/a/"+f.standbyLink(t, 0, "Deacon Norris", token.StandbyJoin), "")
	tok := f.standbyLink(t, 0, "Deacon Norris", token.StandbyWithdraw)

	_, _, body := f.do(t, "GET", "/a/"+tok, "")
	want(t, body, "Withdraw from standby", "Nothing has changed yet")
	if !f.onStandby(t, 0, "Deacon Norris") {
		t.Fatal("withdrawn by opening the link")
	}
	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, body, "You&#39;ve withdrawn from standby")
	if f.onStandby(t, 0, "Deacon Norris") {
		t.Error("still on standby")
	}
	_, _, body = f.do(t, "GET", "/a/"+tok, "")
	want(t, body, "Already done", "already withdrawn")

	// A second withdraw link has nothing left to do.
	_, _, body = f.do(t, "POST", "/a/"+f.standbyLink(t, 0, "Deacon Norris", token.StandbyWithdraw), "")
	want(t, body, "Not on standby")
}

// STB-2: standby links stop working when they expire (at the start of
// the service; see the notice tests).
func TestStandbyLinkExpires(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	s, err := token.NewForService(context.Background(), f.d, f.ss[0].ID, f.officerID(t, "Deacon Norris"), token.StandbyJoin, now)
	if err != nil {
		t.Fatal(err)
	}
	code, _, body := f.do(t, "POST", "/a/"+s, "")
	if code != http.StatusGone {
		t.Errorf("status %d, want 410", code)
	}
	want(t, body, "This link has expired")
	if f.onStandby(t, 0, "Deacon Norris") {
		t.Error("joined with an expired link")
	}
}

// STB-6, STB-4, ACC-7: the administrator sees each service's standby
// list in sign-up order, with tap-to-call, against its target, and the
// positions being offered. Local only.
func TestAdminPageStandbyAndOffers(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	ctx := context.Background()
	if err := officer.SetMobile(ctx, f.d, f.officerID(t, "Deacon Oakley"), "+14075550123"); err != nil {
		t.Fatal(err)
	}
	f.do(t, "POST", "/a/"+f.standbyLink(t, 0, "Deacon Oakley", token.StandbyJoin), "")
	f.do(t, "POST", "/a/"+f.standbyLink(t, 0, "Deacon Norris", token.StandbyJoin), "")
	f.do(t, "POST", "/a/"+f.link(t, f.at(t, 0, "W7"), token.Release, later), "")

	_, _, body := f.do(t, "GET", "/admin", "127.0.0.1:50000")
	want(t, body, "Standby (2 of 2 wanted)", "Standby (0 of 2 wanted)",
		`<li>Deacon Oakley · <a href="tel:&#43;14075550123">Call &#43;14075550123</a></li>`, "<li>Deacon Norris</li>",
		"Being offered", "W7: tier 1, next tier")
	if strings.Index(body, "Deacon Oakley ·") > strings.Index(body, "<li>Deacon Norris</li>") {
		t.Error("standby not in sign-up order")
	}
}
