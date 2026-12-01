package notice_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

func (f fx) leadItems(t *testing.T) []outbox.Item {
	t.Helper()
	its, _ := outbox.List(context.Background(), f.d)
	var out []outbox.Item
	for _, it := range its {
		if it.Kind == notice.KindLeadLineup {
			out = append(out, it)
		}
	}
	return out
}

// DAY-4: at the deadline each day-of lead gets one final lineup for the
// date, holding only the services he leads, names only (ACC-7, NOT-6).
func TestLeadLineup(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	if _, err := notice.EnqueueDay(ctx, f.d, notice.KindFrozen, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	its := f.leadItems(t)
	if len(its) != 1 {
		t.Fatalf("%d lead lineups, want 1 (one lead for both services)", len(its))
	}
	m, err := f.render(t, its[0], deadline)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "lead-lineup.subject", m.Subject+"\n")
	golden(t, "lead-lineup.txt", m.Text)
	golden(t, "lead-lineup.html", m.HTML)
	for _, want := range []string{"Elder Able,", "day-of lead", "1st service, 9:30 am", "2nd service, 11:00 am", "Standby: nobody"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text missing %q", want)
		}
	}
	noContacts(t, m)

	// A second lead for the 2nd service: each gets only his own.
	f2 := newFx(t)
	f2.publish(t)
	archerID := f2.officerID(t, "Elder Archer")
	if err := dayof.SetForService(ctx, f2.d, f2.ss[1].ID, archerID); err != nil {
		t.Fatal(err)
	}
	notice.EnqueueDay(ctx, f2.d, notice.KindFrozen, "2027-01-03", now)
	its = f2.leadItems(t)
	if len(its) != 2 {
		t.Fatalf("%d lead lineups, want 2", len(its))
	}
	notice.EnqueueDay(ctx, f2.d, notice.KindFrozen, "2027-01-03", now) // a repeat queues nothing
	if n := len(f2.leadItems(t)); n != 2 {
		t.Errorf("repeat queued more: %d", n)
	}
	for _, it := range its {
		m, err := f2.render(t, it, deadline)
		if err != nil {
			t.Fatal(err)
		}
		first, second := strings.Contains(m.Text, "1st service"), strings.Contains(m.Text, "2nd service")
		if it.To == person.OfficerRef(archerID) && (first || !second) || it.To != person.OfficerRef(archerID) && (!first || second) {
			t.Errorf("%s got the wrong services:\n%s", it.To, m.Text)
		}
	}
	// No longer leading anything: skipped.
	if err := dayof.SetForService(ctx, f2.d, f2.ss[1].ID, f2.officerID(t, "Elder Bishop")); err != nil {
		t.Fatal(err)
	}
	for _, it := range its {
		if it.To != person.OfficerRef(archerID) {
			continue
		}
		if _, err := f2.render(t, it, deadline); !errors.Is(err, outbox.ErrSkip) {
			t.Errorf("former lead: err = %v, want ErrSkip", err)
		}
	}
}
