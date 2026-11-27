package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/token"
)

var now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

type fx struct {
	d        *sql.DB
	services []lineup.Service
}

func newFx(t *testing.T) fx {
	t.Helper()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	return fx{d, ss}
}

func (f fx) at(t *testing.T, service int, code string) lineup.Assignment {
	t.Helper()
	as, err := lineup.Assignments(context.Background(), f.d, f.services[service].ID)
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

func (f fx) link(t *testing.T, a lineup.Assignment, action string) string {
	t.Helper()
	s, err := token.New(context.Background(), f.d, a.ID, a.OfficerID, action, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fx) state(t *testing.T, a lineup.Assignment) lineup.Assignment {
	t.Helper()
	got, err := lineup.GetAssignment(context.Background(), f.d, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// ACC-5: opening a link (Peek) changes nothing, however often.
func TestPeekChangesNothing(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L1")
	for _, action := range []string{token.Confirm, token.Release} {
		s := f.link(t, a, action)
		for i := 0; i < 3; i++ {
			v, err := flow.Peek(context.Background(), f.d, s, now)
			if err != nil || v.Err != nil {
				t.Fatalf("peek: %v / %v", err, v.Err)
			}
			if v.Officer.ID != a.OfficerID || v.Assignment.ID != a.ID || v.Service.ID != f.services[0].ID {
				t.Errorf("peek shows %+v", v)
			}
		}
		if got := f.state(t, a); got.State != lineup.Assigned || got.OfficerID != a.OfficerID {
			t.Errorf("after peeking %s link: %s", action, got.State)
		}
	}
	var used int
	f.d.QueryRow(`SELECT count(*) FROM action_tokens WHERE used_at IS NOT NULL`).Scan(&used)
	if used != 0 {
		t.Errorf("%d tokens used by peeking", used)
	}
}

func TestPeekReportsBadLinks(t *testing.T) {
	f := newFx(t)
	v, err := flow.Peek(context.Background(), f.d, "nonsense", now)
	if err != nil || !errors.Is(v.Err, token.ErrInvalid) {
		t.Errorf("unknown link: %v / %v", err, v.Err)
	}
	a := f.at(t, 0, "L1")
	s := f.link(t, a, token.Confirm)
	if _, err := flow.Apply(context.Background(), f.d, s, now); err != nil {
		t.Fatal(err)
	}
	v, err = flow.Peek(context.Background(), f.d, s, now)
	if err != nil || !errors.Is(v.Err, token.ErrUsed) || v.Assignment.State != lineup.Confirmed {
		t.Errorf("used link: %v / %v / %s", err, v.Err, v.Assignment.State)
	}
}

// ACC-5, CRC-1: submitting a confirm link confirms, once.
func TestApplyConfirm(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L1")
	s := f.link(t, a, token.Confirm)
	v, err := flow.Apply(context.Background(), f.d, s, now)
	if err != nil {
		t.Fatal(err)
	}
	if v.Assignment.State != lineup.Confirmed {
		t.Errorf("state %s, want confirmed", v.Assignment.State)
	}
	if _, err := flow.Apply(context.Background(), f.d, s, now); !errors.Is(err, token.ErrUsed) {
		t.Errorf("replay: err = %v, want ErrUsed", err)
	}

	// His release link still works after confirming.
	r := f.link(t, a, token.Release)
	if v, err := flow.Apply(context.Background(), f.d, r, now); err != nil || v.Assignment.State != lineup.Open {
		t.Errorf("release after confirm: %v, %s", err, v.Assignment.State)
	}
}

// ACC-5: releasing switches off his other links for that position.
func TestApplyReleaseRevokesOtherLinks(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "W3")
	c := f.link(t, a, token.Confirm)
	r := f.link(t, a, token.Release)
	if _, err := flow.Apply(context.Background(), f.d, r, now); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, a); got.State != lineup.Open || got.OfficerID != 0 {
		t.Errorf("after release: %+v", got)
	}
	if _, err := flow.Apply(context.Background(), f.d, c, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("confirm after release: err = %v, want ErrRevoked", err)
	}
}

// ACC-5: a link works for one assignment only. An RE serving both
// services has a separate link for each.
func TestLinkScopedToOneAssignment(t *testing.T) {
	f := newFx(t)
	first, second := f.at(t, 0, "L1"), f.at(t, 1, "L1")
	if first.OfficerID != second.OfficerID {
		t.Fatal("expected the same RE in L1 at both services")
	}
	if _, err := flow.Apply(context.Background(), f.d, f.link(t, first, token.Release), now); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, second); got.State != lineup.Assigned || got.OfficerID != second.OfficerID {
		t.Errorf("2nd service changed by a 1st-service link: %+v", got)
	}
}

// If the change fails, the token is not used up.
func TestFailedChangeKeepsToken(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L4")
	s := f.link(t, a, token.Confirm)
	if _, err := f.d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, a.ServiceID); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Apply(context.Background(), f.d, s, now); !errors.Is(err, lineup.ErrServiceCancelled) {
		t.Fatalf("err = %v, want ErrServiceCancelled", err)
	}
	if _, err := token.Lookup(context.Background(), f.d, s, now); err != nil {
		t.Errorf("token after failed change: %v, want still usable", err)
	}
}

func TestExpiredLinkRefused(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L5")
	s := f.link(t, a, token.Confirm)
	if _, err := flow.Apply(context.Background(), f.d, s, now.Add(25*time.Hour)); !errors.Is(err, token.ErrExpired) {
		t.Errorf("err = %v, want ErrExpired", err)
	}
	if got := f.state(t, a); got.State != lineup.Assigned {
		t.Errorf("state %s, want assigned", got.State)
	}
}

func TestDeactivatedOfficerLinkRefused(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "W7")
	s := f.link(t, a, token.Confirm)
	if err := officer.SetActive(context.Background(), f.d, a.OfficerID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Apply(context.Background(), f.d, s, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("err = %v, want ErrRevoked", err)
	}
}

// ACC-5: two submissions of the same link at once: exactly one acts.
func TestConcurrentSubmitsActOnce(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 0, "L6")
	s := f.link(t, a, token.Release)

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = flow.Apply(context.Background(), f.d, s, now)
		}(i)
	}
	close(start)
	wg.Wait()

	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, token.ErrUsed):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d submissions succeeded, want exactly 1", ok)
	}
	var events int
	f.d.QueryRow(`SELECT count(*) FROM assignment_events WHERE assignment_id = ? AND to_state = 'open'`, a.ID).Scan(&events)
	if events != 1 {
		t.Errorf("%d release events, want 1", events)
	}
}
