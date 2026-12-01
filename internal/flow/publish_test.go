package flow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/token"
)

// NOT-1, NOT-6: publishing queues one notice per assigned man per
// service, each to one recipient; open positions get none.
// standbyInvites is how many officers the seed invites to stand by for
// 2027-01-03 (STB-1): the 14 Team B deacons, off duty in January, and
// the 14 Team A deacons, each free for one of the two services. REs
// serve both services and TEs never stand by for morning.
const standbyInvites = 28

func TestPublishQueuesOneNoticePerAssignment(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	n, err := flow.Publish(ctx, f.d, "2027-01-03", now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 39 { // 40 positions, one vacant (Team A, 2nd service, W10)
		t.Errorf("queued %d, want 39", n)
	}
	for _, s := range f.services {
		got, _ := lineup.GetService(ctx, f.d, s.ID)
		if got.Status != lineup.Published {
			t.Errorf("service %d status %s, want published", s.ServiceNo, got.Status)
		}
	}
	its, err := outbox.List(ctx, f.d)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	viewers, invites := 0, 0
	for _, it := range its {
		if it.Kind == notice.KindPublished { // NOT-11: one per viewer for the day
			viewers++
			if it.To.Kind != person.Staff {
				t.Errorf("lineup to %s", it.To)
			}
			continue
		}
		if it.Kind == notice.KindPacket { // NFR-13: to the packet mailbox only
			if it.To.Kind != person.Staff {
				t.Errorf("packet to %s", it.To)
			}
			continue
		}
		if it.Kind == notice.KindStandbyInvite { // STB-1: one per officer for the day
			invites++
			if it.To.Kind != person.Officer {
				t.Errorf("standby invitation to %s", it.To)
			}
			continue
		}
		if it.Kind != notice.KindAssigned || it.Channel != outbox.Email || it.Status != outbox.Queued || it.To.Kind != person.Officer {
			t.Errorf("item %+v", it)
		}
		if keys[it.SendKey] {
			t.Errorf("duplicate send key %s", it.SendKey)
		}
		keys[it.SendKey] = true
	}
	if viewers != 2 {
		t.Errorf("%d viewer lineups queued, want 2", viewers)
	}
	if invites != standbyInvites {
		t.Errorf("%d standby invitations queued, want %d", invites, standbyInvites)
	}

	// Publishing again is refused and queues nothing more.
	if _, err := flow.Publish(ctx, f.d, "2027-01-03", now); !errors.Is(err, flow.ErrNotDraft) {
		t.Errorf("second publish: err = %v, want ErrNotDraft", err)
	}
	if again, _ := outbox.List(ctx, f.d); len(again) != len(its) {
		t.Errorf("outbox grew from %d to %d", len(its), len(again))
	}
}

func TestPublishUnknownDate(t *testing.T) {
	f := newFx(t)
	if _, err := flow.Publish(context.Background(), f.d, "2027-02-07", now); err == nil {
		t.Error("want error for a date with no services")
	}
}

// ACC-5: releasing through a link queues one confirmation email;
// confirming queues nothing.
func TestReleaseQueuesConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	a := f.at(t, 0, "L8")

	if _, err := flow.Apply(ctx, f.d, f.link(t, a, token.Confirm), now); err != nil {
		t.Fatal(err)
	}
	if its, _ := outbox.List(ctx, f.d); len(its) != 0 {
		t.Errorf("confirm queued %d messages, want 0", len(its))
	}

	if _, err := flow.Apply(ctx, f.d, f.link(t, a, token.Release), now); err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(ctx, f.d)
	if len(its) != 1 || its[0].Kind != notice.KindReleased || its[0].To != person.OfficerRef(a.OfficerID) {
		t.Fatalf("after release: %+v", its)
	}
}
