package web_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/web"
)

var deadline = time.Date(2027, 1, 1, 17, 0, 0, 0, lineup.Zone)

// doAt serves one request as of a given time.
func (f fx) doAt(t *testing.T, at time.Time, method, path string) (int, string) {
	t.Helper()
	s := &web.Server{TOTP: testTOTP, DB: f.d, Now: func() time.Time { return at }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r := httptest.NewRequest(method, path, nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func showsNumber(body string) bool {
	return strings.Contains(body, "4075550") || strings.Contains(body, "555-")
}

// CRC-7, ACC-7: a man releasing after the deadline is asked to phone the
// day-of lead, with a tap-to-call button, on that release page only, and
// only until the service starts.
func TestLateReleasePageShowsLead(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	starts, _ := f.ss[0].StartsAt()
	baker := f.at(t, 0, "W7")
	release := f.link(t, baker, token.Release, starts)
	late := deadline.Add(time.Hour)

	// Before pressing the button: no number.
	if _, body := f.doAt(t, late, "GET", "/a/"+release); showsNumber(body) {
		t.Error("release page shows a number before releasing")
	}
	code, body := f.doAt(t, late, "POST", "/a/"+release)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, body, "Position released", "the day-of lead, have been told", "Please also phone Elder Able",
		`href="tel:&#43;14075550101"`, "Call Elder Able", "(407) 555-0101")

	// Reopened before the service: shown again. After it starts: never.
	_, body = f.doAt(t, late.Add(time.Hour), "GET", "/a/"+release)
	want(t, body, "Already released", `href="tel:&#43;14075550101"`)
	if _, body = f.doAt(t, starts, "GET", "/a/"+release); showsNumber(body) {
		t.Error("number shown once the service started")
	}
}

// ACC-7: no other page shows a phone number: confirm, release before the
// deadline, claim and standby.
func TestOtherPagesShowNoNumber(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	starts, _ := f.ss[0].StartsAt()
	late := deadline.Add(time.Hour)
	w7 := f.at(t, 0, "W7")
	l2 := f.at(t, 0, "L2")
	confirm := f.link(t, l2, token.Confirm, starts)
	early := f.link(t, w7, token.Release, starts)
	join := f.standbyLink(t, 0, "Deacon Norris", token.StandbyJoin)
	pages := map[string]time.Time{}
	pages["/a/"+confirm] = late
	pages["/a/"+join] = late
	for path, at := range pages {
		for _, m := range []string{"GET", "POST"} {
			if _, body := f.doAt(t, at, m, path); showsNumber(body) {
				t.Errorf("%s %s shows a number", m, path)
			}
		}
	}
	// An early release, then the claim link for that position.
	if _, body := f.doAt(t, now, "POST", "/a/"+early); showsNumber(body) {
		t.Error("early release shows a number")
	}
	claim, err := token.New(ctx, f.d, w7.ID, f.officerID(t, "Deacon Oakley"), token.Claim, deadline)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"GET", "POST"} {
		if _, body := f.doAt(t, now, m, "/a/"+claim); showsNumber(body) {
			t.Errorf("claim %s shows a number", m)
		}
	}
}
