package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) claimLink(t *testing.T, a lineup.Assignment, name string, expires time.Time) string {
	t.Helper()
	s, err := token.New(context.Background(), f.d, a.ID, f.officerID(t, name), token.Claim, expires)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// CRC-1, CRC-8, ACC-5: opening a claim link changes nothing; pressing
// its one button takes the position, confirmed.
func TestClaimPage(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	w10 := f.at(t, 1, "W10") // vacant
	tok := f.claimLink(t, w10, "Deacon Norris", deadline)

	_, _, body := f.do(t, "GET", "/a/"+tok, "")
	want(t, body, "Take this open position", "Wayside 10 (W10)", "1 bread, 1 wine", "Yes, I&#39;ll take it",
		"Nothing has changed yet", "/guide/W10")
	if f.state(t, w10).State != lineup.Open {
		t.Fatal("claimed by opening the link")
	}
	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	want(t, body, "Thank you, the position is yours", "confirmed")
	if got := f.state(t, w10); got.State != lineup.Confirmed || got.OfficerID != f.officerID(t, "Deacon Norris") {
		t.Errorf("after claim: %+v", got)
	}
	_, _, body = f.do(t, "GET", "/a/"+tok, "")
	want(t, body, "Already done", "This position is yours")
}

// CRC-8: a later claimer sees "filled", without a name, and may stand
// by instead when there is room; the one button puts him on standby.
func TestFilledOffersStandby(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	w10 := f.at(t, 1, "W10")
	first := f.claimLink(t, w10, "Deacon Norris", deadline)
	late := f.claimLink(t, w10, "Deacon Oakley", deadline)
	f.do(t, "POST", "/a/"+first, "")

	for _, m := range []string{"GET", "POST"} {
		code, _, body := f.do(t, m, "/a/"+late, "")
		if code != http.StatusOK {
			t.Errorf("%s: status %d", m, code)
		}
		want(t, body, "This position has been filled", `action="/a/`+late+`/standby"`, "Stand by for this service")
		if strings.Contains(body, "Norris") {
			t.Errorf("%s: filled page names who took it", m)
		}
	}
	if f.onStandby(t, 1, "Deacon Oakley") {
		t.Fatal("on standby without pressing the button")
	}
	code, _, body := f.do(t, "POST", "/a/"+late+"/standby", "")
	if code != http.StatusOK {
		t.Fatalf("standby instead: %d %s", code, body)
	}
	want(t, body, "Thank you, you&#39;re on standby")
	if !f.onStandby(t, 1, "Deacon Oakley") {
		t.Error("not on standby")
	}
	// The link is used up: once only.
	_, _, body = f.do(t, "POST", "/a/"+late+"/standby", "")
	want(t, body, "Already done")
}

// No standby button when he can't stand by: the list is full.
func TestFilledWithoutStandbyRoom(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	for _, n := range []string{"Deacon Parker", "Deacon Quinn", "Deacon Reed"} {
		f.do(t, "POST", "/a/"+f.standbyLink(t, 1, n, token.StandbyJoin), "")
	}
	w10 := f.at(t, 1, "W10")
	f.do(t, "POST", "/a/"+f.claimLink(t, w10, "Deacon Norris", deadline), "")
	_, _, body := f.do(t, "GET", "/a/"+f.claimLink(t, w10, "Deacon Oakley", deadline), "")
	want(t, body, "This position has been filled")
	if strings.Contains(body, "/standby") {
		t.Error("standby offered when the list is full")
	}
}

// REC-1: claim links stop working at the deadline.
func TestClaimsClosed(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	tok := f.claimLink(t, f.at(t, 1, "W10"), "Deacon Norris", now) // expired
	code, _, body := f.do(t, "POST", "/a/"+tok, "")
	if code != http.StatusGone {
		t.Errorf("status %d, want 410", code)
	}
	want(t, body, "Claims have closed")
}
