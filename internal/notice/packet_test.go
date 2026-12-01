package notice_test

import (
	"context"
	"testing"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
)

// NFR-13: BuildPacket gathers the active officers, all four roster
// lists, the next lineups not yet started and the rotation order; the
// email's own text holds no contact details.
func TestPacketEmail(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	pk, err := notice.BuildPacket(ctx, f.d, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pk.Officers) == 0 || len(pk.Rosters) != 4 || len(pk.Lineups) != 2 || len(pk.Rotation) == 0 {
		t.Fatalf("packet: %d officers, %d rosters, %d lineups, %d in rotation",
			len(pk.Officers), len(pk.Rosters), len(pk.Lineups), len(pk.Rotation))
	}
	if pk.Lineups[0].State != "Published" || pk.Lineups[0].Lead != "Elder Able" {
		t.Errorf("lineup: %+v", pk.Lineups[0])
	}
	starts, _ := f.ss[0].StartsAt()
	if pk, _ := notice.BuildPacket(ctx, f.d, starts); len(pk.Lineups) != 1 {
		t.Errorf("a started service is still listed: %d lineups", len(pk.Lineups))
	}

	if n, err := notice.EnqueuePacket(ctx, f.d, notice.PacketPublish, "2027-01-03", now); err != nil || n != 1 {
		t.Fatalf("enqueue: %d %v", n, err)
	}
	if n, _ := notice.EnqueuePacket(ctx, f.d, notice.PacketPublish, "2027-01-03", now); n != 1 {
		t.Errorf("holders on repeat: %d", n)
	}
	its, _ := outbox.List(ctx, f.d)
	var it outbox.Item
	var count int
	for _, x := range its {
		if x.Kind == notice.KindPacket {
			it = x
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d packets queued, want 1", count)
	}
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Attachments) != 5 || m.Attachments[0].Name != "packet.html" {
		t.Errorf("attachments: %d", len(m.Attachments))
	}
	golden(t, "fallback-packet.subject", m.Subject+"\n")
	golden(t, "fallback-packet.txt", m.Text)
	golden(t, "fallback-packet.html", m.HTML)
	noContacts(t, outbox.Message{Subject: m.Subject, Text: m.Text, HTML: m.HTML})
}
