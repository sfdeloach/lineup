package flow_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/token"
)

type recorder struct {
	mu   sync.Mutex
	msgs []outbox.Message
}

func (r *recorder) Send(_ context.Context, m outbox.Message) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return "<test@example.org>", nil
}

// NOT-1, NOT-6, NOT-13, ACC-5: publish → deliver → release from the
// delivered link → confirmation delivered.
func TestPublishDeliverRelease(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	rec := &recorder{}
	w := &outbox.Worker{
		DB:       f.d,
		Renderer: notice.Composer{BaseURL: "http://localhost:8080", Now: func() time.Time { return now }},
		Senders:  map[string]outbox.Sender{outbox.Email: rec},
		Now:      func() time.Time { return now },
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	if _, err := flow.Publish(ctx, f.d, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	st, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sent != 42+standbyInvites {
		t.Fatalf("stats %+v, want %d sent (39 men, 2 viewers, %d standby invitations, the fallback packet)", st, 42+standbyInvites, standbyInvites)
	}

	// Each message has one recipient; REs get one position notice per
	// service. Standby invitations are counted apart (STB-1).
	perAddr := map[string]int{}
	invites := 0
	for _, m := range rec.msgs {
		if strings.HasPrefix(m.Subject, "Stand by for Communion?") {
			invites++
			continue
		}
		if strings.HasPrefix(m.Subject, "Communion fallback packet") { // NFR-13
			if m.To.Address != "fallback.packet@example.org" || len(m.Attachments) != 5 {
				t.Errorf("packet to %s with %d files", m.To.Address, len(m.Attachments))
			}
			continue
		}
		perAddr[m.To.Address]++
	}
	if invites != standbyInvites {
		t.Errorf("%d standby invitations, want %d", invites, standbyInvites)
	}
	for addr, n := range perAddr {
		want := 1
		if strings.HasPrefix(addr, "elder.") {
			want = 2
		}
		if n != want {
			t.Errorf("%s got %d messages, want %d", addr, n, want)
		}
	}
	// Two tokens per delivered notice, none stored in the outbox.
	var tokens int
	f.d.QueryRow(`SELECT count(*) FROM action_tokens WHERE action IN ('confirm', 'release')`).Scan(&tokens)
	if tokens != 78 {
		t.Errorf("%d tokens, want 78", tokens)
	}
	its, _ := outbox.List(ctx, f.d)
	for _, it := range its {
		if strings.Contains(string(it.Payload), "/a/") {
			t.Errorf("outbox payload holds a link: %s", it.Payload)
		}
	}

	// Release using the link in Deacon Baker's email.
	var baker outbox.Message
	for _, m := range rec.msgs {
		if m.To.Address == "deacon.baker@example.org" && !strings.HasPrefix(m.Subject, "Stand by") {
			baker = m
		}
	}
	i := strings.Index(baker.Text, "release the position")
	j := strings.Index(baker.Text[i:], "/a/") + i + 3
	link := baker.Text[j : j+token.Length]

	v, err := flow.Apply(ctx, f.d, link, now)
	if err != nil {
		t.Fatal(err)
	}
	if v.Assignment.State != lineup.Open || v.Assignment.Position.Code != "W7" {
		t.Errorf("after release: %+v", v.Assignment)
	}

	st, err = w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// His confirmation, and the offer to the on-duty deacons not already
	// serving: nobody is on standby, so that tier is skipped (CRC-3).
	sent := rec.msgs[len(rec.msgs)-st.Sent:]
	released, offers := 0, 0
	for _, m := range sent {
		switch {
		case m.To.Address == "deacon.baker@example.org" && strings.HasPrefix(m.Subject, "Released: Wayside 7"):
			released++
		case strings.HasPrefix(m.Subject, "Open position: Wayside 7, 1st service"):
			offers++
		default:
			t.Errorf("unexpected %q to %s", m.Subject, m.To.Address)
		}
	}
	if released != 1 || offers == 0 || st.Sent != 1+offers {
		t.Errorf("after release: stats %+v, %d confirmations, %d offers", st, released, offers)
	}

	// Nothing more to send.
	if st, _ := w.RunOnce(ctx); st != (outbox.Stats{}) {
		t.Errorf("third run %+v, want nothing", st)
	}
}
