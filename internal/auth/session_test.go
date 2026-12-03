package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/person"
)

func officerID(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(`SELECT id FROM officers WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func staffID(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(`SELECT id FROM staff WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// ACC-9: an officer's or viewer's session lasts 30 days idle, 90 at
// most.
func TestSessionLifetime(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	able := person.OfficerRef(officerID(t, d, "Elder Able"))
	raw, s, err := auth.Start(ctx, d, able, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := auth.Lookup(ctx, d, raw, now.Add(time.Hour))
	if err != nil || got.Person != able || got.ID != s.ID || got.MFA {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	// Used every 29 days, it lasts until day 90.
	at := now
	for at.Add(29 * 24 * time.Hour).Before(now.Add(auth.Max)) {
		at = at.Add(29 * 24 * time.Hour)
		if _, err := auth.Lookup(ctx, d, raw, at); err != nil {
			t.Fatalf("day %v: %v", at.Sub(now).Hours()/24, err)
		}
	}
	if _, err := auth.Lookup(ctx, d, raw, now.Add(auth.Max)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("at 90 days: %v", err)
	}
	if _, err := auth.Lookup(ctx, d, raw, now.Add(time.Hour)); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("an expired session was not deleted: %v", err)
	}

	// Idle for 30 days, it ends.
	raw, _, _ = auth.Start(ctx, d, able, now)
	if _, err := auth.Lookup(ctx, d, raw, now.Add(auth.Idle)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("idle 30 days: %v", err)
	}
	for _, bad := range []string{"", "x", raw[:42]} {
		if _, err := auth.Lookup(ctx, d, bad, now); !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// ACC-6, ACC-9: passing the authenticator step gives the session a new
// ID and an administrator's lifetimes: 2 hours idle, 12 at most.
func TestSessionMFA(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	avery := person.StaffRef(staffID(t, d, "Admin Avery"))
	old, s, _ := auth.Start(ctx, d, avery, now)
	raw, s, err := auth.PassMFA(ctx, d, s, now.Add(time.Minute))
	if err != nil || !s.MFA || raw == old {
		t.Fatalf("PassMFA: %+v %v", s, err)
	}
	if _, err := auth.Lookup(ctx, d, old, now.Add(2*time.Minute)); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("the ID from before the step still works: %v", err)
	}
	at := now.Add(time.Minute)
	for range 5 { // used every 1h59m: fine until 12 hours
		at = at.Add(2*time.Hour - time.Minute)
		if _, err := auth.Lookup(ctx, d, raw, at); err != nil {
			t.Fatalf("at %v: %v", at.Sub(now), err)
		}
	}
	if _, err := auth.Lookup(ctx, d, raw, now.Add(time.Minute+auth.AdminMax)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("at 12 hours: %v", err)
	}
	raw, s, _ = auth.Start(ctx, d, avery, now)
	raw, _, _ = auth.PassMFA(ctx, d, s, now)
	if _, err := auth.Lookup(ctx, d, raw, now.Add(auth.AdminIdle)); !errors.Is(err, auth.ErrExpired) {
		t.Errorf("idle 2 hours: %v", err)
	}
}

// ACC-9: sign out, sign out everywhere, and pruning.
func TestSessionEnd(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	able := person.OfficerRef(officerID(t, d, "Elder Able"))
	archer := person.OfficerRef(officerID(t, d, "Elder Archer"))
	a1, s1, _ := auth.Start(ctx, d, able, now)
	a2, _, _ := auth.Start(ctx, d, able, now)
	b1, _, _ := auth.Start(ctx, d, archer, now)

	if err := auth.End(ctx, d, s1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Lookup(ctx, d, a1, now); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("after sign out: %v", err)
	}
	if _, err := auth.Lookup(ctx, d, a2, now); err != nil {
		t.Errorf("his other session: %v", err)
	}
	n, err := auth.EndAll(ctx, d, able)
	if err != nil || n != 1 {
		t.Errorf("EndAll: %d %v", n, err)
	}
	if _, err := auth.Lookup(ctx, d, a2, now); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("after sign out everywhere: %v", err)
	}
	if _, err := auth.Lookup(ctx, d, b1, now); err != nil {
		t.Errorf("another man's session: %v", err)
	}

	// Prune: Archer's idle session and an old link go; a fresh one stays.
	request(t, d, "elder.able@example.org", "", now)
	request(t, d, "elder.able@example.org", "", now.Add(47*time.Hour))
	if err := auth.Prune(ctx, d, now.Add(auth.Idle)); err != nil {
		t.Fatal(err)
	}
	var sessions, links int
	d.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	d.QueryRow(`SELECT count(*) FROM sign_in_links`).Scan(&links)
	if sessions != 0 || links != 0 {
		t.Errorf("after pruning at 30 days: %d sessions, %d links", sessions, links)
	}
}

func TestCSRF(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	raw, _, _ := auth.Start(ctx, d, person.OfficerRef(officerID(t, d, "Elder Able")), now)
	other, _, _ := auth.Start(ctx, d, person.OfficerRef(officerID(t, d, "Elder Able")), now)
	tok := auth.CSRF(raw)
	if tok == raw || len(tok) != 43 {
		t.Errorf("CSRF = %q", tok)
	}
	if !auth.CheckCSRF(raw, tok) {
		t.Error("its own token refused")
	}
	for _, bad := range []string{"", auth.CSRF(other), tok[:42], raw} {
		if auth.CheckCSRF(raw, bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
