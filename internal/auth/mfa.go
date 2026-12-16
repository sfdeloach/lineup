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

// ErrNoKey is returned when there is no TOTP key to seal or open
// secrets with.
var ErrNoKey = errors.New("auth: no TOTP key configured (LINEUP_TOTP_KEY_FILE)")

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
// A secret that box can't open is an error wrapping totp.ErrOtherKey or
// totp.ErrSealed.
func Pending(ctx context.Context, q Querier, box *totp.Box, p person.Ref) ([]byte, bool, error) {
	if box == nil {
		return nil, false, ErrNoKey
	}
	var sealed []byte
	err := q.QueryRowContext(ctx, `SELECT sealed FROM totp WHERE `+holder(p)+` = ? AND confirmed_at IS NULL`,
		p.ID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	secret, err := box.Open(p.String(), sealed)
	if err != nil {
		return nil, false, fmt.Errorf("auth: %s's authenticator app: %w", p, err)
	}
	return secret, true, nil
}

// StartEnrol makes a new secret for a person setting up his app,
// replacing any he didn't finish. It refuses (ErrEnrolled) if he has an
// app already.
func StartEnrol(ctx context.Context, q Querier, box *totp.Box, p person.Ref, now time.Time) ([]byte, error) {
	if box == nil {
		return nil, ErrNoKey
	}
	if ok, err := Enrolled(ctx, q, p); err != nil {
		return nil, err
	} else if ok {
		return nil, ErrEnrolled
	}
	secret := totp.NewSecret()
	if _, err := q.ExecContext(ctx, `DELETE FROM totp WHERE `+holder(p)+` = ?`, p.ID); err != nil {
		return nil, err
	}
	_, err := q.ExecContext(ctx, `INSERT INTO totp (`+holder(p)+`, sealed, created_at) VALUES (?, ?, ?)`,
		p.ID, box.Seal(p.String(), secret), fmtTime(now))
	return secret, err
}

// ConfirmEnrol finishes setting up a person's app when the code he typed
// is right, and makes his recovery codes. It returns the codes, to show
// him once; ok is false for a wrong code.
func ConfirmEnrol(ctx context.Context, tx *sql.Tx, box *totp.Box, p person.Ref, code string, now time.Time) (codes []string, ok bool, err error) {
	secret, pending, err := Pending(ctx, tx, box, p)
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
// if so uses it up. A secret that box can't open is an error wrapping
// totp.ErrOtherKey or totp.ErrSealed, never a pass.
func CheckCode(ctx context.Context, q Querier, box *totp.Box, p person.Ref, code string, now time.Time) (bool, error) {
	if box == nil {
		return false, ErrNoKey
	}
	var sealed []byte
	var last int64
	err := q.QueryRowContext(ctx, `SELECT sealed, last_step FROM totp WHERE `+holder(p)+` = ? AND confirmed_at IS NOT NULL`,
		p.ID).Scan(&sealed, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	secret, err := box.Open(p.String(), sealed)
	if err != nil {
		return false, fmt.Errorf("auth: %s's authenticator app: %w", p, err)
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

// SealedWithOther counts the authenticator apps whose secret box can't
// open because another key sealed it: after a lost or wrong key file.
func SealedWithOther(ctx context.Context, q Querier, box *totp.Box) (int, error) {
	rows, err := q.QueryContext(ctx, `SELECT sealed FROM totp`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var sealed []byte
		if err := rows.Scan(&sealed); err != nil {
			return 0, err
		}
		if !box.SealedWith(sealed) {
			n++
		}
	}
	return n, rows.Err()
}

// Rekey seals every authenticator secret again with a new key, to
// rotate the TOTP key (ACC-6). It refuses, changing nothing, if any
// secret won't open with the old key. It returns how many it resealed.
func Rekey(ctx context.Context, tx *sql.Tx, old, new *totp.Box) (int, error) {
	if old == nil || new == nil {
		return 0, ErrNoKey
	}
	type row struct {
		id     int64
		holder string
		sealed []byte
	}
	rs, err := tx.QueryContext(ctx, `SELECT id, officer_id, staff_id, sealed FROM totp ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var all []row
	for rs.Next() {
		var r row
		var off, st sql.NullInt64
		if err := rs.Scan(&r.id, &off, &st, &r.sealed); err != nil {
			rs.Close()
			return 0, err
		}
		r.holder = refOf(off, st).String()
		all = append(all, r)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return 0, err
	}
	for _, r := range all {
		secret, err := old.Open(r.holder, r.sealed)
		if err != nil {
			return 0, fmt.Errorf("auth: %s's authenticator app: %w", r.holder, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE totp SET sealed = ? WHERE id = ?`, new.Seal(r.holder, secret), r.id); err != nil {
			return 0, err
		}
	}
	return len(all), nil
}

// CheckKey reports whether box can open a person's authenticator app:
// nil if so, or if he has none. Otherwise ErrNoKey, or an error wrapping
// totp.ErrOtherKey or totp.ErrSealed. It lets a page say so before he
// types a code.
func CheckKey(ctx context.Context, q Querier, box *totp.Box, p person.Ref) error {
	if box == nil {
		return ErrNoKey
	}
	var sealed []byte
	err := q.QueryRowContext(ctx, `SELECT sealed FROM totp WHERE `+holder(p)+` = ?`, p.ID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !box.SealedWith(sealed) {
		return fmt.Errorf("auth: %s's authenticator app: %w", p, totp.ErrOtherKey)
	}
	return nil
}
