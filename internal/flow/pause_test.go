package flow_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/settings"
)

// deliverAt runs the outbox worker once as of t, paused or not by the
// settings, the way serve wires it.
func (f fx) deliverAt(tb testing.TB, rec *recorder, t time.Time) outbox.Stats {
	tb.Helper()
	at := func() time.Time { return t }
	w := &outbox.Worker{
		DB: f.d, Renderer: notice.Composer{BaseURL: "http://localhost:8080", Now: at},
		Senders: map[string]outbox.Sender{outbox.Email: rec}, Hold: settings.Hold(f.d),
		Now: at, Log: slog.New(slog.DiscardHandler),
	}
	st, err := w.RunOnce(context.Background())
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

func (f fx) statuses(t *testing.T) map[string]map[string]int {
	t.Helper()
	its, _ := outbox.List(context.Background(), f.d)
	m := map[string]map[string]int{}
	for _, it := range its {
		if m[it.Kind] == nil {
			m[it.Kind] = map[string]int{}
		}
		m[it.Kind][it.Status]++
	}
	return m
}

// NFR-9: paused, jobs still run on time and their messages wait in the
// outbox; on resume they're sent, except any that no longer apply.
func TestPauseHoldsMessages(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	rec := &recorder{}
	if err := settings.SetPaused(ctx, f.d, true, "cli"); err != nil {
		t.Fatal(err)
	}

	f.tickAt(t, utc("2026-12-24T14:00:00Z")) // publish, paused
	if st := f.deliverAt(t, rec, utc("2026-12-24T14:01:00Z")); !st.Held || len(rec.msgs) != 0 {
		t.Fatalf("paused delivery: %+v, %d sent", st, len(rec.msgs))
	}
	if f.service(t, 0).Status != lineup.Published {
		t.Fatal("publish didn't run while paused")
	}
	f.tickAt(t, utc("2026-12-30T14:00:00Z")) // reminders, paused
	f.tickAt(t, utc("2027-01-01T22:00:00Z")) // deadline, paused: still freezes
	if !f.service(t, 0).Frozen() {
		t.Fatal("lineup didn't freeze while paused")
	}
	f.deliverAt(t, rec, utc("2027-01-01T22:01:00Z"))
	if len(rec.msgs) != 0 {
		t.Fatalf("%d sent while paused", len(rec.msgs))
	}

	// Resumed after the deadline: reminders no longer apply; the rest go.
	if err := settings.SetPaused(ctx, f.d, false, "cli"); err != nil {
		t.Fatal(err)
	}
	f.deliverAt(t, rec, utc("2027-01-02T12:00:00Z"))
	st := f.statuses(t)
	if st[notice.KindReminder][outbox.Skipped] != 39 || st[notice.KindReminder][outbox.Sent] != 0 {
		t.Errorf("reminders: %v", st[notice.KindReminder])
	}
	for _, k := range []string{notice.KindAssigned, notice.KindPublished, notice.KindSummary, notice.KindFrozen, notice.KindStandbyInvite, notice.KindLeadLineup, notice.KindPacket} {
		if st[k][outbox.Queued] != 0 || st[k][outbox.Sent] == 0 || st[k][outbox.Skipped] != 0 {
			t.Errorf("%s: %v", k, st[k])
		}
	}
	// 39 positions, 2 published lineups, 1 summary, 2 final lineups,
	// the invitations, the day-of lead's final lineup (DAY-4) and the
	// fallback packet at publishing and at freezing (NFR-13).
	if want := 39 + 2 + 1 + 2 + standbyInvites + 1 + 2; len(rec.msgs) != want {
		t.Errorf("sent %d on resume, want %d", len(rec.msgs), want)
	}
}

// NFR-9: a message held until its service has started is not sent.
func TestPauseHeldPastServiceStart(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	rec := &recorder{}
	settings.SetPaused(ctx, f.d, true, "cli")
	f.tickAt(t, utc("2026-12-24T14:00:00Z"))
	settings.SetPaused(ctx, f.d, false, "cli")
	f.deliverAt(t, rec, utc("2027-01-03T17:00:00Z")) // noon on the day: both services started
	// Only the fallback packet still applies: it isn't about one service.
	if len(rec.msgs) != 1 || !strings.HasPrefix(rec.msgs[0].Subject, "Communion fallback packet") {
		t.Errorf("sent %d after the services started", len(rec.msgs))
	}
	if st := f.statuses(t); st[notice.KindAssigned][outbox.Skipped] != 39 || st[notice.KindPublished][outbox.Skipped] != 2 {
		t.Errorf("statuses %v", st)
	}
}
