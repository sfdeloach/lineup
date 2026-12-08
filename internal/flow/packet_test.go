package flow_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/staff"
)

func (f fx) sweep(t *testing.T, at time.Time) {
	t.Helper()
	if err := flow.Sweep(f.d, nil)(context.Background(), at); err != nil {
		t.Fatal(err)
	}
}

func (f fx) packets(t *testing.T) []outbox.Item {
	t.Helper()
	its, _ := outbox.List(context.Background(), f.d)
	var out []outbox.Item
	for _, it := range its {
		if it.Kind == notice.KindPacket {
			out = append(out, it)
		}
	}
	return out
}

// NFR-13: the fallback packet goes to the packet mailbox when a date
// publishes and when it freezes, and at least weekly; it carries the
// packet's five files, holds the contacts only in them, and is never
// sent to anyone else.
func TestFallbackPacket(t *testing.T) {
	f := newFx(t)
	f.tickAt(t, utc("2026-12-24T14:00:00Z")) // publish
	ps := f.packets(t)
	if len(ps) != 1 || !strings.Contains(ps[0].SendKey, ":publish:2027-01-03:") {
		t.Fatalf("after publish: %+v", ps)
	}
	box, _ := person.Lookup(context.Background(), f.d, ps[0].To)
	if box.Name != "Fallback Mailbox" {
		t.Errorf("packet to %s", box.Name)
	}

	rec := &recorder{}
	f.deliverAt(t, rec, utc("2026-12-24T14:01:00Z"))
	var m *outbox.Message
	for i := range rec.msgs {
		if strings.HasPrefix(rec.msgs[i].Subject, "Communion fallback packet") {
			if m != nil {
				t.Fatal("two packets sent")
			}
			m = &rec.msgs[i]
		}
	}
	if m == nil {
		t.Fatal("no packet sent")
	}
	if m.To.Address != "fallback.packet@example.org" || len(m.Attachments) != 5 {
		t.Fatalf("packet to %s with %d files", m.To.Address, len(m.Attachments))
	}
	if strings.Contains(m.Text+m.HTML, "@example.org") || strings.Contains(m.Text+m.HTML, "555") {
		t.Error("the packet email body holds contact details")
	}
	html := string(m.Attachments[0].Data)
	for _, want := range []string{"elder.able@example.org", "(407) 555-0101", "Team B, 2nd service", "Sunday, January 3, 2027, 1st service"} {
		if !strings.Contains(html, want) {
			t.Errorf("packet.html missing %q", want)
		}
	}

	// Weekly: nothing new within the week, one once it has passed.
	f.sweep(t, utc("2026-12-30T14:00:00Z"))
	if n := len(f.packets(t)); n != 1 {
		t.Errorf("within the week: %d packets", n)
	}
	f.sweep(t, utc("2026-12-31T14:01:00Z"))
	ps = f.packets(t)
	if len(ps) != 2 || !strings.Contains(ps[1].SendKey, ":week:2026-12-31:") {
		t.Fatalf("after a week: %+v", ps)
	}
	f.sweep(t, utc("2026-12-31T15:00:00Z"))
	if n := len(f.packets(t)); n != 2 {
		t.Errorf("a second sweep queued another: %d", n)
	}

	// Freezing sends it again.
	f.tickAt(t, utc("2027-01-01T22:00:00Z"))
	ps = f.packets(t)
	if len(ps) != 3 || !strings.Contains(ps[2].SendKey, ":freeze:2027-01-03:") {
		t.Fatalf("after freezing: %+v", ps)
	}
}

// NFR-13: with no mailbox, the administrator is alerted (once a day),
// and a packet queued for a mailbox that loses the role isn't sent.
func TestFallbackPacketNoMailbox(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	box, _ := staff.ByName(ctx, f.d, "Fallback Mailbox")
	f.tickAt(t, utc("2026-12-24T14:00:00Z"))
	if err := access.Revoke(ctx, f.d, person.StaffRef(box.ID), access.Packet); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	f.deliverAt(t, rec, utc("2026-12-24T14:01:00Z"))
	for _, m := range rec.msgs {
		if strings.HasPrefix(m.Subject, "Communion fallback packet") {
			t.Error("packet sent to a mailbox without the role")
		}
	}
	if st := f.statuses(t); st[notice.KindPacket][outbox.Skipped] != 1 {
		t.Errorf("packet statuses %v", st[notice.KindPacket])
	}

	f.sweep(t, utc("2026-12-31T15:00:00Z"))
	f.sweep(t, utc("2026-12-31T16:00:00Z"))
	as, _ := alert.Open(ctx, f.d)
	var n int
	for _, a := range as {
		if a.Kind == alert.Packet {
			n++
			if !strings.Contains(a.Message, "Roles screen") || strings.Contains(a.Message, "@") {
				t.Errorf("alert: %s", a.Message)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d packet alerts, want 1", n)
	}
}

type failing struct{}

func (failing) Send(context.Context, outbox.Message) (string, error) {
	return "", errors.New("mailbox full")
}

// NFR-13, NOT-9: a packet that can't be sent raises the failed-message
// alert, naming the mailbox and the packet, never an address.
func TestFallbackPacketSendFails(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	if err := settings.SetPaused(ctx, f.d, false, "cli"); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, utc("2026-12-20T14:00:00Z")) // no packet yet: the weekly one
	if len(f.packets(t)) != 1 {
		t.Fatal("no weekly packet")
	}
	at := utc("2026-12-20T14:01:00Z")
	w := &outbox.Worker{DB: f.d, Renderer: notice.Composer{BaseURL: "http://localhost:8080", Now: func() time.Time { return at }},
		Senders: map[string]outbox.Sender{outbox.Email: failing{}}, Now: func() time.Time { return at },
		MaxAttempts: 1, Log: slog.New(slog.DiscardHandler)}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, utc("2026-12-20T14:02:00Z"))
	as, _ := alert.Open(ctx, f.d)
	var found bool
	for _, a := range as {
		if a.Kind == alert.SendFailed && strings.Contains(a.Message, "Fallback Mailbox (the fallback packet)") {
			found = true
			if strings.Contains(a.Message, "@") || strings.Contains(a.Message, "mailbox full") {
				t.Errorf("alert shows an address or error: %s", a.Message)
			}
		}
	}
	if !found {
		t.Errorf("no failed-send alert for the packet: %+v", as)
	}
}
