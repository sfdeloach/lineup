package flow_test

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/scheduler"
)

var actionLink = regexp.MustCompile(`/a/([A-Za-z0-9_-]{22})`)

// firstLink returns the token of the first action link in a message.
func firstLink(t *testing.T, m outbox.Message) string {
	t.Helper()
	got := actionLink.FindStringSubmatch(m.Text)
	if got == nil {
		t.Fatalf("no link in %q", m.Subject)
	}
	return got[1]
}

// sentSince returns the messages recorded after the first n.
func (r *recorder) since(n int) []outbox.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]outbox.Message(nil), r.msgs[n:]...)
}

// CRC-3, CRC-5, CRC-6, CRC-8, STB-1, STB-5, NOT-4: a released morning
// position goes, by email, to standby at once, then the on-duty deacons
// after 24 hours, then the off-duty deacons after another 24; an
// off-duty deacon claims it from his email, and an earlier offer then
// says "filled".
func TestReleaseThroughTiersToClaim(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	rec := &recorder{}
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, lineup.Zone)
	tick := func(at time.Time) {
		t.Helper()
		s := &scheduler.Scheduler{DB: f.d, Runs: flow.Jobs(), Now: func() time.Time { return at },
			Log: slog.New(slog.DiscardHandler), Sweep: flow.Sweep(f.d, nil)}
		if _, err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := flow.Publish(ctx, f.d, "2027-01-03", t0); err != nil {
		t.Fatal(err)
	}
	f.deliverAt(t, rec, t0)

	// Deacon Norris (Team B) stands by for the 1st service from his invitation.
	var invite outbox.Message
	for _, m := range rec.since(0) {
		if m.To.Address == "deacon.norris@example.org" && strings.HasPrefix(m.Subject, "Stand by") {
			invite = m
		}
	}
	if _, err := flow.Apply(ctx, f.d, firstLink(t, invite), t0); err != nil {
		t.Fatal(err)
	}

	// Deacon Baker releases W7 in the 1st service.
	n := len(rec.since(0))
	baker := f.at(t, 0, "W7")
	if _, err := flow.Apply(ctx, f.d, f.link(t, baker, "release"), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.deliverAt(t, rec, t0.Add(time.Hour))
	tier := func(since int, wantTeam string) (map[string]outbox.Message, int) {
		t.Helper()
		got := map[string]outbox.Message{}
		for _, m := range rec.since(since) {
			if !strings.HasPrefix(m.Subject, "Open position: Wayside 7, 1st service") {
				continue
			}
			got[m.To.Address] = m
			if wantTeam == "" {
				continue
			}
			o, err := officer.ByName(ctx, f.d, m.To.Name)
			if err != nil {
				t.Fatal(err)
			}
			if o.Office != officer.Deacon || o.Team != wantTeam {
				t.Errorf("offer to %s (%s %s), want Team %s deacons", o.Name, o.Office, o.Team, wantTeam)
			}
		}
		return got, len(rec.since(0))
	}
	standbyOffers, n := tier(n, "")
	if len(standbyOffers) != 1 || standbyOffers["deacon.norris@example.org"].Subject == "" {
		t.Fatalf("standby tier: %v", standbyOffers)
	}

	// 24 hours on, the on-duty (Team A) deacons; a minute early, nothing.
	tick(t0.Add(25*time.Hour - time.Minute))
	f.deliverAt(t, rec, t0.Add(25*time.Hour-time.Minute))
	if early, _ := tier(n, ""); len(early) != 0 {
		t.Fatalf("tier 2 went out early: %d", len(early))
	}
	tick(t0.Add(25 * time.Hour))
	f.deliverAt(t, rec, t0.Add(25*time.Hour))
	onDuty, n := tier(n, "A")
	if len(onDuty) == 0 {
		t.Fatal("no on-duty offers")
	}

	// Another 24 hours on, the off-duty (Team B) deacons, but not Norris again.
	tick(t0.Add(49 * time.Hour))
	f.deliverAt(t, rec, t0.Add(49*time.Hour))
	offDuty, _ := tier(n, "B")
	if len(offDuty) == 0 || offDuty["deacon.norris@example.org"].Subject != "" {
		t.Fatalf("off-duty tier: %d offers, Norris again: %v", len(offDuty), offDuty["deacon.norris@example.org"].Subject != "")
	}

	// An off-duty deacon claims it from his email.
	var claimer outbox.Message
	for _, m := range offDuty {
		claimer = m
		break
	}
	v, err := flow.Apply(ctx, f.d, firstLink(t, claimer), t0.Add(50*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if v.Assignment.State != lineup.Confirmed || v.Officer.Email != claimer.To.Address {
		t.Errorf("after claim: %+v", v.Assignment)
	}
	// Norris's earlier offer now says filled.
	if _, err := flow.Apply(ctx, f.d, firstLink(t, standbyOffers["deacon.norris@example.org"]), t0.Add(51*time.Hour)); !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("earlier offer after the claim: err = %v, want ErrFilled", err)
	}
}
