package notice_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// ACC-4: the sign-in email carries a link made as it is sent, working
// for 15 minutes from then, and nothing but the man's own name.
func TestSignInEmail(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	asked := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC) // 3:00 pm Eastern
	if err := auth.Request(ctx, d, "elder.able@example.org", "/me", asked); err != nil {
		t.Fatal(err)
	}
	items, _ := outbox.List(ctx, d)
	it := items[len(items)-1]
	if it.Kind != notice.KindSignIn {
		t.Fatalf("queued %s", it.Kind)
	}
	sent := asked.Add(time.Minute)
	c := notice.Composer{BaseURL: "https://lineup.example.org", Now: func() time.Time { return sent }}
	tx, _ := d.Begin()
	m, err := c.Render(ctx, tx, it)
	if err != nil {
		t.Fatal(err)
	}
	tx.Commit()

	if m.To.Address != "elder.able@example.org" || m.Subject != "Your sign-in link for Lineup" {
		t.Errorf("to %v, subject %q", m.To, m.Subject)
	}
	i := strings.Index(m.Text, "https://lineup.example.org/signin/")
	if i < 0 {
		t.Fatalf("no link in:\n%s", m.Text)
	}
	tok := strings.Fields(m.Text[i+len("https://lineup.example.org/signin/"):])[0]
	l, err := auth.LookupLink(ctx, d, tok, sent.Add(14*time.Minute))
	if err != nil || l.Next != "/me" {
		t.Errorf("link: %+v %v", l, err)
	}
	if _, err := auth.LookupLink(ctx, d, tok, sent.Add(15*time.Minute)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("after 15 minutes: %v", err)
	}
	for _, want := range []string{"until 3:16 pm", "works once", "ignore this email"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, m.Text)
		}
	}
	if !strings.Contains(m.HTML, "/signin/"+tok) {
		t.Error("html lacks the link")
	}
	if strings.Contains(m.Text+m.HTML, "555") {
		t.Error("a phone number in the sign-in email")
	}
}

// ACC-6: a used recovery code is reported to its owner.
func TestRecoveryUsedEmail(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	var avery int64
	d.QueryRow(`SELECT id FROM staff WHERE name = 'Admin Avery'`).Scan(&avery)
	if err := notice.EnqueueRecoveryUsed(ctx, d, person.StaffRef(avery), 2, "x1", now); err != nil {
		t.Fatal(err)
	}
	items, _ := outbox.List(ctx, d)
	c := notice.Composer{BaseURL: "https://lineup.example.org", Now: func() time.Time { return now }}
	tx, _ := d.Begin()
	defer tx.Rollback()
	m, err := c.Render(ctx, tx, items[len(items)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"You have 2 left", "make a new set", "https://lineup.example.org/me", "If this wasn't you"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, m.Text)
		}
	}
}
