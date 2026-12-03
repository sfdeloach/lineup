package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
)

// The authenticator-app step and recovery codes (ACC-6). Setting up the
// app, making new recovery codes, using one and resetting are in the
// audit log (ACC-8), under the person, never with a secret or a code.

// MaxFailures is how many wrong codes a session may have before it ends.
const MaxFailures = 5

// Audit actions.
const (
	ActEnrolled     = "totp-enrolled"
	ActReset        = "totp-reset"
	ActNewCodes     = "recovery-codes-new"
	ActRecoveryUsed = "recovery-code-used"
)

// ErrEnrolled is returned when setting up an app for someone who
// already has one: it must be reset first.
var ErrEnrolled = errors.New("auth: an authenticator app is already set up")

func auditPerson(ctx context.Context, q Querier, actor string, p person.Ref, action string, now time.Time) error {
	who, err := person.Lookup(ctx, q, p)
	if err != nil {
		return err
	}
	kind := audit.Staff
	if p.Kind == person.Officer {
		kind = audit.Officer
	}
	return audit.Record(ctx, q, audit.Entry{At: now, Actor: actor, Kind: kind, SubjectID: p.ID,
		Subject: who.Name, Action: action})
}

// Enrolled reports whether a person has set up an authenticator app.
func Enrolled(ctx context.Context, q Querier, p person.Ref) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM totp WHERE `+holder(p)+` = ? AND confirmed_at IS NOT NULL`,
		p.ID).Scan(&n)
	return n > 0, err
}

// Pending returns the secret of an app being set up, if there is one.
func Pending(ctx context.Context, q Querier, p person.Ref) ([]byte, bool, error) {
	var secret []byte
	err := q.QueryRowContext(ctx, `SELECT secret FROM totp WHERE `+holder(p)+` = ? AND confirmed_at IS NULL`,
		p.ID).Scan(&secret)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return secret, err == nil, err
}

// StartEnrol makes a new secret for a person setting up his app,
// replacing any he didn't finish. It refuses (ErrEnrolled) if he has an
// app already.
func StartEnrol(ctx context.Context, q Querier, p person.Ref, now time.Time) ([]byte, error) {
	if ok, err := Enrolled(ctx, q, p); err != nil {
		return nil, err
	} else if ok {
		return nil, ErrEnrolled
	}
	secret := totp.NewSecret()
	if _, err := q.ExecContext(ctx, `DELETE FROM totp WHERE `+holder(p)+` = ?`, p.ID); err != nil {
		return nil, err
	}
	_, err := q.ExecContext(ctx, `INSERT INTO totp (`+holder(p)+`, secret, created_at) VALUES (?, ?, ?)`,
		p.ID, secret, fmtTime(now))
	return secret, err
}

// ConfirmEnrol finishes setting up a person's app when the code he typed
// is right, and makes his recovery codes. It returns the codes, to show
// him once; ok is false for a wrong code.
func ConfirmEnrol(ctx context.Context, tx *sql.Tx, p person.Ref, code string, now time.Time) (codes []string, ok bool, err error) {
	secret, pending, err := Pending(ctx, tx, p)
	if err != nil || !pending {
		return nil, false, err
	}
	step, ok := totp.Verify(secret, code, now, 0)
	if !ok {
		return nil, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE totp SET confirmed_at = ?, last_step = ? WHERE `+holder(p)+` = ?`,
		fmtTime(now), step, p.ID); err != nil {
		return nil, false, err
	}
	if codes, err = newCodes(ctx, tx, p, now); err != nil {
		return nil, false, err
	}
	return codes, true, auditPerson(ctx, tx, p.String(), p, ActEnrolled, now)
}

// CheckCode reports whether a code from a person's app is right now, and
// if so uses it up.
func CheckCode(ctx context.Context, q Querier, p person.Ref, code string, now time.Time) (bool, error) {
	var secret []byte
	var last int64
	err := q.QueryRowContext(ctx, `SELECT secret, last_step FROM totp WHERE `+holder(p)+` = ? AND confirmed_at IS NOT NULL`,
		p.ID).Scan(&secret, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	step, ok := totp.Verify(secret, code, now, last)
	if !ok {
		return false, nil
	}
	// The condition makes two requests with the same code race safely.
	res, err := q.ExecContext(ctx, `UPDATE totp SET last_step = ? WHERE `+holder(p)+` = ? AND last_step < ?`, step, p.ID, step)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func newCodes(ctx context.Context, q Querier, p person.Ref, now time.Time) ([]string, error) {
	if _, err := q.ExecContext(ctx, `DELETE FROM recovery_codes WHERE `+holder(p)+` = ?`, p.ID); err != nil {
		return nil, err
	}
	codes := totp.NewRecoveryCodes()
	for _, c := range codes {
		if _, err := q.ExecContext(ctx, `INSERT INTO recovery_codes (`+holder(p)+`, code_hash, created_at) VALUES (?, ?, ?)`,
			p.ID, totp.HashRecovery(c), fmtTime(now)); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// NewRecoveryCodes replaces a person's recovery codes with a new set and
// returns it, to show him once.
func NewRecoveryCodes(ctx context.Context, tx *sql.Tx, p person.Ref, now time.Time) ([]string, error) {
	if ok, err := Enrolled(ctx, tx, p); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("auth: %s has no authenticator app", p)
	}
	codes, err := newCodes(ctx, tx, p, now)
	if err != nil {
		return nil, err
	}
	return codes, auditPerson(ctx, tx, p.String(), p, ActNewCodes, now)
}

// UseRecovery uses up one of a person's recovery codes, in place of a
// code from his app, and returns how many he has left.
func UseRecovery(ctx context.Context, tx *sql.Tx, p person.Ref, code string, now time.Time) (left int, ok bool, err error) {
	h := totp.HashRecovery(code)
	if h == nil {
		return 0, false, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ?
		WHERE `+holder(p)+` = ? AND code_hash = ? AND used_at IS NULL`, fmtTime(now), p.ID, h)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, false, nil
	}
	if left, err = RecoveryLeft(ctx, tx, p); err != nil {
		return 0, false, err
	}
	return left, true, auditPerson(ctx, tx, p.String(), p, ActRecoveryUsed, now)
}

// RecoveryLeft counts a person's unused recovery codes.
func RecoveryLeft(ctx context.Context, q Querier, p person.Ref) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE `+holder(p)+` = ? AND used_at IS NULL`,
		p.ID).Scan(&n)
	return n, err
}

// Reset removes a person's app and recovery codes and signs him out
// everywhere, for a lost phone (NFR-5). His next sign-in sets up an app
// again. actor is who did it: another administrator, or cli. It
// reports whether he had anything to remove.
func Reset(ctx context.Context, tx *sql.Tx, actor string, p person.Ref, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM totp WHERE `+holder(p)+` = ?`, p.ID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE `+holder(p)+` = ?`, p.ID); err != nil {
		return false, err
	}
	if _, err := EndAll(ctx, tx, p); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	return true, auditPerson(ctx, tx, actor, p, ActReset, now)
}

// Failed counts a wrong code typed in a session. At MaxFailures the
// session ends, and Failed reports true: a new sign-in link is needed.
func Failed(ctx context.Context, q Querier, sessionID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `UPDATE sessions SET failures = failures + 1 WHERE id = ? RETURNING failures`,
		sessionID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if n >= MaxFailures {
		return true, End(ctx, q, sessionID)
	}
	return false, nil
}
