package auth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

var now = time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)

// queued returns the sign-in items in the outbox.
func queued(t *testing.T, d *sql.DB) []outbox.Item {
	t.Helper()
	all, err := outbox.List(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	var out []outbox.Item
	for _, it := range all {
		if it.Kind == auth.Kind {
			out = append(out, it)
		}
	}
	return out
}

func request(t *testing.T, d *sql.DB, email, next string, at time.Time) {
	t.Helper()
	if err := auth.Request(context.Background(), d, email, next, at); err != nil {
		t.Fatalf("Request(%q): %v", email, err)
	}
}

// issue sends the link for an item: what the outbox's renderer does.
func issue(t *testing.T, d *sql.DB, it outbox.Item, at time.Time) (string, person.Ref, error) {
	t.Helper()
	var p auth.Payload
	if err := json.Unmarshal(it.Payload, &p); err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	tok, ref, err := auth.Issue(context.Background(), tx, p.LinkID, at)
	if err == nil {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	return tok, ref, err
}

// ACC-4: who is sent a link. Everyone else gets the same answer and
// nothing is queued, so the page reveals nothing about an address.
func TestRequestWho(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	if _, err := d.Exec(`UPDATE officers SET active = 0 WHERE name = 'Elder Dawson'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO staff (name, email) VALUES ('Staff Noel', 'staff.noel@example.org')`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		email string
		sent  bool
	}{
		{"admin.avery@example.org", true},      // administrator (staff)
		{"ASSISTANT.FORD@example.org", true},   // viewer, any case
		{" elder.able@example.org ", true},     // officer, spaces trimmed
		{"deacon.zeller@example.org", true},    // deacon
		{"pastor.allen@example.org", true},     // pastor
		{"fallback.packet@example.org", false}, // the packet mailbox (NFR-13)
		{"elder.dawson@example.org", false},    // inactive
		{"staff.noel@example.org", false},      // staff with no role
		{"nobody@example.org", false},          // unknown
		{"not an address", false},
		{"", false},
	} {
		before := len(queued(t, d))
		if err := auth.Request(ctx, d, c.email, "", now); err != nil {
			t.Fatalf("%q: %v", c.email, err)
		}
		if got := len(queued(t, d)) - before; got != map[bool]int{true: 1, false: 0}[c.sent] {
			t.Errorf("%q: %d queued, want sent=%v", c.email, got, c.sent)
		}
	}
	var n int
	d.QueryRow(`SELECT count(*) FROM sign_in_links`).Scan(&n)
	if n != 5 {
		t.Errorf("%d link rows, want 5", n)
	}
}

// At most 3 links per person in 15 minutes; the rest are dropped
// silently, and the window moves on.
func TestRequestLimit(t *testing.T) {
	d := dbtest.Seeded(t)
	for i := range 5 {
		request(t, d, "elder.able@example.org", "", now.Add(time.Duration(i)*time.Minute))
	}
	if n := len(queued(t, d)); n != auth.LinkLimit {
		t.Errorf("%d queued, want %d", n, auth.LinkLimit)
	}
	request(t, d, "elder.able@example.org", "", now.Add(16*time.Minute))
	if n := len(queued(t, d)); n != auth.LinkLimit+1 {
		t.Errorf("after the window: %d queued", n)
	}
	// Another person's limit is his own.
	request(t, d, "elder.archer@example.org", "", now)
	if n := len(queued(t, d)); n != auth.LinkLimit+2 {
		t.Errorf("another man: %d queued", n)
	}
}

// ACC-5: opening (LookupLink) changes nothing; the link works once, for
// 15 minutes from sending, and using it uses up his other links too.
func TestLinkLifecycle(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	request(t, d, "elder.able@example.org", "/me", now)
	request(t, d, "elder.able@example.org", "", now)
	items := queued(t, d)
	sent := now.Add(2 * time.Minute)
	tok, ref, err := issue(t, d, items[0], sent)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := issue(t, d, items[1], sent)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := person.Lookup(ctx, d, ref)
	if p.Name != "Elder Able" {
		t.Errorf("issued for %v", p)
	}

	for range 2 {
		l, err := auth.LookupLink(ctx, d, tok, sent.Add(time.Minute))
		if err != nil || l.Person != ref || l.Next != "/me" {
			t.Fatalf("lookup: %+v %v", l, err)
		}
	}
	if _, err := auth.LookupLink(ctx, d, tok, sent.Add(auth.LinkLife)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("at 15 minutes: %v", err)
	}
	for _, bad := range []string{"", "short", tok[:42] + "!", tok[1:] + "A"} {
		if _, err := auth.LookupLink(ctx, d, bad, sent); !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}

	consume := func(tk string, at time.Time) error {
		tx, _ := d.Begin()
		defer tx.Rollback()
		_, err := auth.ConsumeLink(ctx, tx, tk, at)
		if err == nil {
			tx.Commit()
		}
		return err
	}
	if err := consume(tok, sent.Add(auth.LinkLife)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("consume expired: %v", err)
	}
	if err := consume(tok, sent.Add(time.Minute)); err != nil {
		t.Fatalf("consume: %v", err)
	}
	if err := consume(tok, sent.Add(time.Minute)); !errors.Is(err, auth.ErrUsed) {
		t.Errorf("second use: %v", err)
	}
	if err := consume(other, sent.Add(time.Minute)); !errors.Is(err, auth.ErrUsed) {
		t.Errorf("his other link: %v", err)
	}
}

// A link is not sent once it no longer applies.
func TestIssueSkips(t *testing.T) {
	d := dbtest.Seeded(t)
	request(t, d, "elder.able@example.org", "", now)
	request(t, d, "assistant.ford@example.org", "", now)
	items := queued(t, d)

	// Asked for over an hour ago.
	if _, _, err := issue(t, d, items[0], now.Add(61*time.Minute)); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("stale: %v", err)
	}
	// Deactivated since asking.
	if _, err := d.Exec(`UPDATE staff SET active = 0 WHERE name = 'Assistant Ford'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := issue(t, d, items[1], now.Add(time.Minute)); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("deactivated: %v", err)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/admin/officers?done=x": "/admin/officers?done=x",
		"/me":                    "/me",
		"":                       "",
		"https://evil.example":   "",
		"//evil.example/x":       "",
		"/\\evil.example":        "",
		"/a\nb":                  "",
		"admin":                  "",
		"/signin/abc":            "",
		"/signout":               "",
	} {
		if got := auth.SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// Pruning old links never lets a new request reuse an old one's ID,
// which names its email in the outbox: a reused send key is dropped.
func TestLinkIDsNotReused(t *testing.T) {
	d := dbtest.Seeded(t)
	request(t, d, "elder.able@example.org", "", now)
	if err := auth.Prune(context.Background(), d, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	request(t, d, "elder.able@example.org", "", now.Add(48*time.Hour))
	if n := len(queued(t, d)); n != 2 {
		t.Errorf("%d sign-in emails queued after pruning, want 2", n)
	}
}
