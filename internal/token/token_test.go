package token_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/token"
)

var now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

// fixture returns a database with one generated Sunday and the first
// service's L1 assignment.
func fixture(t *testing.T) (*sql.DB, lineup.Assignment) {
	t.Helper()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	as, err := lineup.Assignments(context.Background(), d, ss[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return d, as[0]
}

func issue(t *testing.T, d *sql.DB, a lineup.Assignment, action string, expires time.Time) string {
	t.Helper()
	s, err := token.New(context.Background(), d, a.ID, a.OfficerID, action, expires)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ACC-5: tokens are short, URL-safe, random, and stored only as hashes.
func TestNewStoresOnlyHash(t *testing.T) {
	d, a := fixture(t)
	s := issue(t, d, a, token.Confirm, now.Add(time.Hour))
	if len(s) != token.Length {
		t.Errorf("token length %d, want %d", len(s), token.Length)
	}
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			t.Fatalf("token %q has non-URL-safe character %q", s, c)
		}
	}
	if s2 := issue(t, d, a, token.Confirm, now.Add(time.Hour)); s2 == s {
		t.Error("two tokens are equal")
	}

	// Nothing stored contains the token string.
	rows, err := d.Query(`SELECT token_hash, assignment_id, officer_id, action, expires_at FROM action_tokens`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var h []byte
		var aid, oid int64
		var act, exp string
		rows.Scan(&h, &aid, &oid, &act, &exp)
		if len(h) != 32 || bytes.Contains(h, []byte(s)) || bytes.Contains([]byte(act+exp), []byte(s)) {
			t.Errorf("stored row reveals token: %x %s %s", h, act, exp)
		}
	}
}

// ACC-5: looking a token up changes nothing; it is scoped to one
// officer, assignment and action.
func TestLookupIsReadOnlyAndScoped(t *testing.T) {
	d, a := fixture(t)
	s := issue(t, d, a, token.Release, now.Add(time.Hour))
	for i := 0; i < 3; i++ {
		tok, err := token.Lookup(context.Background(), d, s, now)
		if err != nil {
			t.Fatal(err)
		}
		if tok.AssignmentID != a.ID || tok.OfficerID != a.OfficerID || tok.Action != token.Release || tok.Used {
			t.Errorf("lookup %d: %+v", i, tok)
		}
	}
}

func TestRejected(t *testing.T) {
	ctx := context.Background()
	d, a := fixture(t)

	for _, s := range []string{"", "short", "!!!!!!!!!!!!!!!!!!!!!!", "AAAAAAAAAAAAAAAAAAAAAA"} {
		if _, err := token.Lookup(ctx, d, s, now); !errors.Is(err, token.ErrInvalid) {
			t.Errorf("Lookup(%q): err = %v, want ErrInvalid", s, err)
		}
		if _, err := token.Consume(ctx, d, s, now); !errors.Is(err, token.ErrInvalid) {
			t.Errorf("Consume(%q): err = %v, want ErrInvalid", s, err)
		}
	}

	expired := issue(t, d, a, token.Confirm, now)
	if _, err := token.Lookup(ctx, d, expired, now); !errors.Is(err, token.ErrExpired) {
		t.Errorf("expired lookup: err = %v", err)
	}
	if _, err := token.Consume(ctx, d, expired, now); !errors.Is(err, token.ErrExpired) {
		t.Errorf("expired consume: err = %v", err)
	}

	used := issue(t, d, a, token.Confirm, now.Add(time.Hour))
	if _, err := token.Consume(ctx, d, used, now); err != nil {
		t.Fatal(err)
	}
	if _, err := token.Consume(ctx, d, used, now); !errors.Is(err, token.ErrUsed) {
		t.Errorf("second consume: err = %v, want ErrUsed", err)
	}
	if tok, err := token.Lookup(ctx, d, used, now); !errors.Is(err, token.ErrUsed) || !tok.Used {
		t.Errorf("lookup used: %+v, %v", tok, err)
	}

	revoked := issue(t, d, a, token.Confirm, now.Add(time.Hour))
	if err := token.RevokeAssignment(ctx, d, a.ID, a.OfficerID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := token.Consume(ctx, d, revoked, now); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("revoked consume: err = %v, want ErrRevoked", err)
	}
	// Revoking doesn't rewrite history: a used token still reads as used.
	if _, err := token.Lookup(ctx, d, used, now); !errors.Is(err, token.ErrUsed) {
		t.Errorf("used token after revoke: err = %v, want ErrUsed", err)
	}

	if _, err := token.New(ctx, d, a.ID, a.OfficerID, "delete", now.Add(time.Hour)); err == nil {
		t.Error("unknown action: want error")
	}
}

// Consuming inside a transaction that rolls back leaves the token unused.
func TestConsumeRollsBackWithTransaction(t *testing.T) {
	ctx := context.Background()
	d, a := fixture(t)
	s := issue(t, d, a, token.Confirm, now.Add(time.Hour))
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := token.Consume(ctx, tx, s, now); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if _, err := token.Lookup(ctx, d, s, now); err != nil {
		t.Errorf("after rollback: %v, want usable", err)
	}
}

// ACC-5, CRC-8: a claim token acts on one position, like confirm and
// release, and names that position's service.
func TestClaimTokenNamesPositionAndService(t *testing.T) {
	ctx := context.Background()
	d, a := fixture(t)
	s := issue(t, d, a, token.Claim, now.Add(time.Hour))
	tok, err := token.Lookup(ctx, d, s, now)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Action != token.Claim || tok.AssignmentID != a.ID || tok.ServiceID != a.ServiceID {
		t.Errorf("claim token = %+v, want assignment %d in service %d", tok, a.ID, a.ServiceID)
	}
	if _, err := token.New(ctx, d, a.ID, a.OfficerID, token.StandbyJoin, now.Add(time.Hour)); err == nil {
		t.Error("standby action on a position: want error")
	}
	if _, err := token.New(ctx, d, 999999, a.OfficerID, token.Claim, now.Add(time.Hour)); err == nil {
		t.Error("claim token for a missing assignment: want error")
	}
}

// STB-1, STB-2: standby tokens act on one service, not a position.
func TestStandbyTokens(t *testing.T) {
	ctx := context.Background()
	d, a := fixture(t)
	for _, action := range []string{token.StandbyJoin, token.StandbyWithdraw} {
		s, err := token.NewForService(ctx, d, a.ServiceID, a.OfficerID, action, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		tok, err := token.Lookup(ctx, d, s, now)
		if err != nil {
			t.Fatal(err)
		}
		if tok.Action != action || tok.ServiceID != a.ServiceID || tok.AssignmentID != 0 || tok.OfficerID != a.OfficerID {
			t.Errorf("%s token = %+v", action, tok)
		}
		if _, err := token.Consume(ctx, d, s, now); err != nil {
			t.Errorf("%s consume: %v", action, err)
		}
		if _, err := token.Consume(ctx, d, s, now); !errors.Is(err, token.ErrUsed) {
			t.Errorf("%s second consume: err = %v, want ErrUsed", action, err)
		}
	}
	for _, action := range []string{token.Confirm, token.Release, token.Claim, "delete"} {
		if _, err := token.NewForService(ctx, d, a.ServiceID, a.OfficerID, action, now.Add(time.Hour)); err == nil {
			t.Errorf("NewForService(%q): want error", action)
		}
	}
	// The database holds the same rule (0013).
	if _, err := d.ExecContext(ctx, `INSERT INTO action_tokens (token_hash, service_id, officer_id, action, expires_at)
		VALUES (randomblob(32), ?, ?, 'claim', '2027-01-01T00:00:00Z')`, a.ServiceID, a.OfficerID); err == nil {
		t.Error("claim token with no assignment accepted")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO action_tokens (token_hash, service_id, assignment_id, officer_id, action, expires_at)
		VALUES (randomblob(32), ?, ?, ?, 'standby-join', '2027-01-01T00:00:00Z')`, a.ServiceID, a.ID, a.OfficerID); err == nil {
		t.Error("standby token with an assignment accepted")
	}
}
