package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"

	"github.com/sfdeloach/lineup/internal/person"
)

// Session lifetimes (ACC-9). A session ends when it has been idle too
// long, or at its absolute end, whichever comes first. Once the
// authenticator-app step is passed (an administrator's session), both
// are much shorter.
const (
	Idle         = 30 * 24 * time.Hour
	Max          = 90 * 24 * time.Hour
	AdminIdle    = 2 * time.Hour
	AdminMax     = 12 * time.Hour
	touchEvery   = time.Minute // last_seen_at is written at most this often
	linkKeepDays = 1           // sign-in link rows are kept this long, for the limit
)

// Session is a signed-in session. The ID that signs it in lives only in
// the person's cookie.
type Session struct {
	ID        int64
	Person    person.Ref
	CreatedAt time.Time
	LastSeen  time.Time
	ExpiresAt time.Time
	MFA       bool // passed the authenticator-app step (ACC-6)
}

// idle is how long this session may go unused.
func (s Session) idle() time.Duration {
	if s.MFA {
		return AdminIdle
	}
	return Idle
}

// Start begins a session for a person and returns its secret ID, for
// the cookie. Call it after the person has proved who he is (a sign-in
// link), in the same transaction.
func Start(ctx context.Context, q Querier, p person.Ref, now time.Time) (string, Session, error) {
	raw := newSecret()
	s := Session{Person: p, CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(Max)}
	res, err := q.ExecContext(ctx, `INSERT INTO sessions (token_hash, `+holder(p)+`, created_at, last_seen_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, hash(raw), p.ID, fmtTime(now), fmtTime(now), fmtTime(s.ExpiresAt))
	if err != nil {
		return "", Session{}, err
	}
	s.ID, err = res.LastInsertId()
	return raw, s, err
}

// Lookup returns the session for a cookie's ID, and notes that it was
// used. A session past its idle or absolute end returns ErrExpired and
// is deleted; an unknown ID returns ErrInvalid. Whether the person may
// still sign in, and what he may do, is checked by the caller from his
// roles now.
func Lookup(ctx context.Context, q Querier, raw string, now time.Time) (Session, error) {
	if !wellFormed(raw) {
		return Session{}, ErrInvalid
	}
	var s Session
	var o, st sql.NullInt64
	var created, seen, expires string
	var mfa sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, officer_id, staff_id, created_at, last_seen_at, expires_at, mfa_at
		FROM sessions WHERE token_hash = ?`, hash(raw)).Scan(&s.ID, &o, &st, &created, &seen, &expires, &mfa)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrInvalid
	}
	if err != nil {
		return Session{}, err
	}
	s.Person, s.MFA = refOf(o, st), mfa.Valid
	if s.CreatedAt, err = parseTime(created); err != nil {
		return Session{}, err
	}
	if s.LastSeen, err = parseTime(seen); err != nil {
		return Session{}, err
	}
	if s.ExpiresAt, err = parseTime(expires); err != nil {
		return Session{}, err
	}
	if !now.Before(s.ExpiresAt) || now.Sub(s.LastSeen) >= s.idle() {
		_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, s.ID)
		return Session{}, errors.Join(ErrExpired, err)
	}
	if now.Sub(s.LastSeen) >= touchEvery {
		if _, err := q.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, fmtTime(now), s.ID); err != nil {
			return Session{}, err
		}
		s.LastSeen = now
	}
	return s, nil
}

// PassMFA records that the session's person passed the authenticator-
// app step. The session gets a new secret ID, returned for the cookie,
// so an ID seen before this step is worth nothing after it; and it now
// has an administrator's shorter lifetimes.
func PassMFA(ctx context.Context, q Querier, s Session, now time.Time) (string, Session, error) {
	raw := newSecret()
	end := now.Add(AdminMax)
	if s.ExpiresAt.Before(end) {
		end = s.ExpiresAt
	}
	res, err := q.ExecContext(ctx, `UPDATE sessions SET token_hash = ?, mfa_at = ?, last_seen_at = ?, expires_at = ?
		WHERE id = ?`, hash(raw), fmtTime(now), fmtTime(now), fmtTime(end), s.ID)
	if err != nil {
		return "", Session{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", Session{}, ErrInvalid
	}
	s.MFA, s.LastSeen, s.ExpiresAt = true, now, end
	return raw, s, nil
}

// End signs one session out.
func End(ctx context.Context, q Querier, id int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

// EndAll signs a person out everywhere: when he asks, and when he is
// deactivated or loses the administrator role. It returns how many
// sessions ended.
func EndAll(ctx context.Context, q Querier, p person.Ref) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE `+holder(p)+` = ?`, p.ID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Prune deletes sessions that have ended and sign-in links more than a
// day old (they only matter for the request limit). flow.Sweep calls
// it.
func Prune(ctx context.Context, q Querier, now time.Time) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?
		OR (mfa_at IS NOT NULL AND last_seen_at <= ?)`,
		fmtTime(now), fmtTime(now.Add(-Idle)), fmtTime(now.Add(-AdminIdle))); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM sign_in_links WHERE created_at <= ?`,
		fmtTime(now.AddDate(0, 0, -linkKeepDays)))
	return err
}

// CSRF is the form token for a session: every form on a signed-in page
// carries it, and every signed-in POST must return it. It is derived
// from the session's secret ID, so nothing more is stored, and it
// reveals nothing about the ID.
func CSRF(raw string) string {
	h := sha256.Sum256([]byte("csrf:" + raw))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// CheckCSRF reports whether a submitted form token is the session's.
func CheckCSRF(raw, got string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(CSRF(raw)), []byte(got)) == 1
}
