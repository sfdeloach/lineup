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
	if st.Sent != 41 {
		t.Fatalf("stats %+v, want 41 sent (39 men, 2 viewers)", st)
	}

	// Each message has one recipient; REs get one message per service.
	perAddr := map[string]int{}
	for _, m := range rec.msgs {
		perAddr[m.To.Address]++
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
	f.d.QueryRow(`SELECT count(*) FROM action_tokens`).Scan(&tokens)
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
		if m.To.Address == "deacon.baker@example.org" {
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
	last := rec.msgs[len(rec.msgs)-1]
	if st.Sent != 1 || last.To.Address != "deacon.baker@example.org" || !strings.HasPrefix(last.Subject, "Released: Wayside 7") {
		t.Errorf("confirmation: stats %+v, last %q to %s", st, last.Subject, last.To.Address)
	}

	// Nothing more to send.
	if st, _ := w.RunOnce(ctx); st != (outbox.Stats{}) {
		t.Errorf("third run %+v, want nothing", st)
	}
}
