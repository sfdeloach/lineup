// Package token issues and checks per-action link tokens (ACC-5).
//
// A token works for one officer and one action: on one position
// (confirm, release, claim) or, for standby, on one service. It is 16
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

// Actions a token can authorize. Confirm, Release and Claim act on one
// position; StandbyJoin and StandbyWithdraw on one service (STB-1, STB-2).
const (
	Confirm         = "confirm"
	Release         = "release"
	Claim           = "claim"
	StandbyJoin     = "standby-join"
	StandbyWithdraw = "standby-withdraw"
)

// OnPosition reports whether an action acts on one position, as opposed
// to a whole service.
func OnPosition(action string) bool {
	return action == Confirm || action == Release || action == Claim
}

// OnService reports whether an action acts on a service's standby list.
func OnService(action string) bool {
	return action == StandbyJoin || action == StandbyWithdraw
}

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
	ServiceID    int64
	AssignmentID int64 // 0 for a standby token
	OfficerID    int64
	Action       string
	ExpiresAt    time.Time
	Used         bool
	UsedAt       time.Time // when it was used; zero if not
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

// New issues a token for one officer, position (assignment) and action
// (Confirm, Release or Claim), valid until expires. It returns the token
// string to put in a link; only its hash is kept.
func New(ctx context.Context, q Querier, assignmentID, officerID int64, action string, expires time.Time) (string, error) {
	if !OnPosition(action) {
		return "", fmt.Errorf("token: %q is not an action on a position", action)
	}
	s, err := random()
	if err != nil {
		return "", err
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO action_tokens (token_hash, service_id, assignment_id, officer_id, action, expires_at)
		SELECT ?, service_id, id, ?, ?, ? FROM assignments WHERE id = ?`,
		hash(s), officerID, action, expires.UTC().Format(stamp), assignmentID)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", fmt.Errorf("token: assignment %d not found", assignmentID)
	}
	return s, nil
}

// NewForService issues a standby token (StandbyJoin or StandbyWithdraw)
// for one officer and service, valid until expires.
func NewForService(ctx context.Context, q Querier, serviceID, officerID int64, action string, expires time.Time) (string, error) {
	if !OnService(action) {
		return "", fmt.Errorf("token: %q is not an action on a service", action)
	}
	s, err := random()
	if err != nil {
		return "", err
	}
	if _, err := q.ExecContext(ctx, `
		INSERT INTO action_tokens (token_hash, service_id, officer_id, action, expires_at)
		VALUES (?, ?, ?, ?, ?)`,
		hash(s), serviceID, officerID, action, expires.UTC().Format(stamp)); err != nil {
		return "", err
	}
	return s, nil
}

func random() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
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
	var assignment sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT id, service_id, assignment_id, officer_id, action, expires_at, used_at, revoked_at
		FROM action_tokens WHERE token_hash = ?`, hash(s)).
		Scan(&t.ID, &t.ServiceID, &assignment, &t.OfficerID, &t.Action, &expires, &used, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrInvalid
	}
	if err != nil {
		return Token{}, err
	}
	t.AssignmentID = assignment.Int64
	if t.ExpiresAt, err = time.Parse(stamp, expires); err != nil {
		return Token{}, err
	}
	t.Used, t.Revoked = used.Valid, revoked.Valid
	if used.Valid {
		if t.UsedAt, err = time.Parse(stamp, used.String); err != nil {
			return Token{}, err
		}
	}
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

// RevokeService switches off every unused link for a service, on any
// of its positions or its standby list, when the service is moved or
// cancelled (CAL-5, ACC-5). It returns how many were revoked.
func RevokeService(ctx context.Context, q Querier, serviceID int64, now time.Time) (int64, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE action_tokens SET revoked_at = ?
		WHERE service_id = ? AND used_at IS NULL AND revoked_at IS NULL`,
		now.UTC().Format(stamp), serviceID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeOfficerService switches off an officer's unused links for one
// service, on its positions or its standby list, such as when he is
// marked unavailable for it (OFF-8, ACC-5). It returns how many.
func RevokeOfficerService(ctx context.Context, q Querier, serviceID, officerID int64, now time.Time) (int64, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE action_tokens SET revoked_at = ?
		WHERE service_id = ? AND officer_id = ? AND used_at IS NULL AND revoked_at IS NULL`,
		now.UTC().Format(stamp), serviceID, officerID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeOfficer switches off every unused link an officer holds, on any
// position or service, such as when he is deactivated (OFF-3, ACC-5).
// It returns how many were revoked.
func RevokeOfficer(ctx context.Context, q Querier, officerID int64, now time.Time) (int64, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE action_tokens SET revoked_at = ?
		WHERE officer_id = ? AND used_at IS NULL AND revoked_at IS NULL`,
		now.UTC().Format(stamp), officerID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
