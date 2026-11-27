// Package token issues and checks per-action link tokens (ACC-5).
//
// A token works for one officer, one assignment and one action. It is 16
// random bytes written as 22 URL-safe characters, short enough for a
// text message later (/a/<token>). Only its SHA-256 hash is stored.
// Opening a link only looks a token up; it is used up when the action is
// submitted.
package token

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// Actions a token can authorize.
const (
	Confirm = "confirm"
	Release = "release"
)

// Length is the length of a token string.
const Length = 22

const stamp = "2006-01-02T15:04:05Z" // stored times, UTC

var (
	ErrInvalid = errors.New("token: link not recognized")
	ErrExpired = errors.New("token: link has expired")
	ErrUsed    = errors.New("token: link already used")
	ErrRevoked = errors.New("token: link no longer valid")
)

// Token is a stored token. The token string itself is never stored.
type Token struct {
	ID           int64
	AssignmentID int64
	OfficerID    int64
	Action       string
	ExpiresAt    time.Time
	Used         bool
	Revoked      bool
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// New issues a token for one officer, assignment and action, valid until
// expires. It returns the token string to put in a link; only its hash is
// kept.
func New(ctx context.Context, q Querier, assignmentID, officerID int64, action string, expires time.Time) (string, error) {
	if action != Confirm && action != Release {
		return "", fmt.Errorf("token: unknown action %q", action)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	s := base64.RawURLEncoding.EncodeToString(b[:])
	if _, err := q.ExecContext(ctx, `
		INSERT INTO action_tokens (token_hash, assignment_id, officer_id, action, expires_at)
		VALUES (?, ?, ?, ?, ?)`,
		hash(s), assignmentID, officerID, action, expires.UTC().Format(stamp)); err != nil {
		return "", err
	}
	return s, nil
}

// wellFormed rejects anything that can't be a token before touching the
// database.
func wellFormed(s string) bool {
	if len(s) != Length {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil
}

// Lookup returns the token for s without changing anything. It is what
// opening a link does. An unusable token returns the token with
// ErrExpired, ErrUsed or ErrRevoked, so the page can say why.
func Lookup(ctx context.Context, q Querier, s string, now time.Time) (Token, error) {
	if !wellFormed(s) {
		return Token{}, ErrInvalid
	}
	var t Token
	var expires string
	var used, revoked sql.NullString
	err := q.QueryRowContext(ctx, `
		SELECT id, assignment_id, officer_id, action, expires_at, used_at, revoked_at
		FROM action_tokens WHERE token_hash = ?`, hash(s)).
		Scan(&t.ID, &t.AssignmentID, &t.OfficerID, &t.Action, &expires, &used, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrInvalid
	}
	if err != nil {
		return Token{}, err
	}
	if t.ExpiresAt, err = time.Parse(stamp, expires); err != nil {
		return Token{}, err
	}
	t.Used, t.Revoked = used.Valid, revoked.Valid
	switch {
	case t.Revoked:
		return t, ErrRevoked
	case t.Used:
		return t, ErrUsed
	case !now.Before(t.ExpiresAt):
		return t, ErrExpired
	}
	return t, nil
}

// Consume uses up the token for s and returns it. Call it inside the
// same transaction as the change it authorizes, so the token is used if
// and only if the change is made. Of two concurrent calls, exactly one
// succeeds; the other gets ErrUsed.
func Consume(ctx context.Context, q Querier, s string, now time.Time) (Token, error) {
	if !wellFormed(s) {
		return Token{}, ErrInvalid
	}
	n := now.UTC().Format(stamp)
	res, err := q.ExecContext(ctx, `
		UPDATE action_tokens SET used_at = ?
		WHERE token_hash = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		n, hash(s), n)
	if err != nil {
		return Token{}, err
	}
	if k, _ := res.RowsAffected(); k == 0 {
		// Explain why: unknown, revoked, used or expired.
		t, err := Lookup(ctx, q, s, now)
		if err == nil {
			err = ErrExpired // expired in the instant between the two queries
		}
		return t, err
	}
	t, err := Lookup(ctx, q, s, now)
	if errors.Is(err, ErrUsed) {
		err = nil // used just now, by us
	}
	return t, err
}

// RevokeAssignment switches off an officer's unused tokens for an
// assignment, such as his confirm link once he has released (ACC-5).
func RevokeAssignment(ctx context.Context, q Querier, assignmentID, officerID int64, now time.Time) error {
	_, err := q.ExecContext(ctx, `
		UPDATE action_tokens SET revoked_at = ?
		WHERE assignment_id = ? AND officer_id = ? AND used_at IS NULL AND revoked_at IS NULL`,
		now.UTC().Format(stamp), assignmentID, officerID)
	return err
}
