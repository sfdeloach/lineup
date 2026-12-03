package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// Kind is the outbox kind of a sign-in email. The outbox sends it even
// while messages are paused: it is asked for in the moment and carries
// no lineup news (NFR-9).
const Kind = "sign-in"

const (
	// LinkLife is how long a sign-in link works after it is sent.
	LinkLife = 15 * time.Minute
	// LinkWindow and LinkLimit bound how often one person can be sent a
	// link: at most LinkLimit asked for within LinkWindow.
	LinkWindow = 15 * time.Minute
	LinkLimit  = 3
	// linkStale is how old an unsent request can be before it is no
	// longer sent (the outbox was down, say): the person will have asked
	// again or given up.
	linkStale = time.Hour
)

// Payload is what a sign-in outbox item carries.
type Payload struct {
	LinkID int64 `json:"link_id"`
}

// Request asks for a sign-in link for whoever has this email address,
// to go to next afterwards. It queues the email when the address
// belongs to someone who may sign in and hasn't asked LinkLimit times
// within LinkWindow; otherwise it does nothing. The caller can't tell
// which, so the page says the same thing either way and doesn't reveal
// whether an address is known.
func Request(ctx context.Context, d *sql.DB, email, next string, now time.Time) error {
	email = strings.TrimSpace(email)
	if !officer.ValidEmail(email) {
		return nil
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := person.ByEmail(ctx, tx, email)
	if errors.Is(err, person.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ok, err := MaySignIn(ctx, tx, p.Ref); err != nil || !ok {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sign_in_links WHERE `+holder(p.Ref)+` = ? AND created_at > ?`,
		p.Ref.ID, fmtTime(now.Add(-LinkWindow))).Scan(&n); err != nil {
		return err
	}
	if n >= LinkLimit {
		return nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO sign_in_links (`+holder(p.Ref)+`, next, created_at) VALUES (?, ?, ?)`,
		p.Ref.ID, SafeNext(next), fmtTime(now))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(Payload{LinkID: id})
	if _, err := outbox.Enqueue(ctx, tx, outbox.Item{SendKey: "sign-in:" + strconv.FormatInt(id, 10),
		Channel: outbox.Email, Kind: Kind, To: p.Ref, Payload: payload}, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Issue makes the token for a requested link as its email is sent, and
// returns it with the person it signs in. It is called inside the
// outbox's sending transaction, so the token exists only if the email
// is marked as sent. Sending again (a retry) replaces the token. It
// returns outbox.ErrSkip when the link is no longer wanted: used,
// asked for too long ago, or for someone who may no longer sign in.
func Issue(ctx context.Context, tx *sql.Tx, linkID int64, now time.Time) (string, person.Ref, error) {
	var o, s sql.NullInt64
	var created string
	var used sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT officer_id, staff_id, created_at, used_at FROM sign_in_links WHERE id = ?`, linkID).
		Scan(&o, &s, &created, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return "", person.Ref{}, fmt.Errorf("%w: sign-in link %d is gone", outbox.ErrSkip, linkID)
	}
	if err != nil {
		return "", person.Ref{}, err
	}
	ref := refOf(o, s)
	at, err := parseTime(created)
	if err != nil {
		return "", person.Ref{}, err
	}
	if used.Valid || now.Sub(at) > linkStale {
		return "", person.Ref{}, fmt.Errorf("%w: sign-in link %d used or asked for too long ago", outbox.ErrSkip, linkID)
	}
	if ok, err := MaySignIn(ctx, tx, ref); err != nil {
		return "", person.Ref{}, err
	} else if !ok {
		return "", person.Ref{}, fmt.Errorf("%w: %s may not sign in", outbox.ErrSkip, ref)
	}
	tok := newSecret()
	if _, err := tx.ExecContext(ctx, `UPDATE sign_in_links SET token_hash = ?, expires_at = ? WHERE id = ?`,
		hash(tok), fmtTime(now.Add(LinkLife)), linkID); err != nil {
		return "", person.Ref{}, err
	}
	return tok, ref, nil
}

// Link is a sent sign-in link.
type Link struct {
	ID        int64
	Person    person.Ref
	Next      string
	ExpiresAt time.Time
}

// LookupLink returns the link for a token without changing anything:
// what opening the link does. A link that can't be used returns
// ErrInvalid, ErrUsed or ErrExpired, so the page can say why.
func LookupLink(ctx context.Context, q Querier, tok string, now time.Time) (Link, error) {
	if !wellFormed(tok) {
		return Link{}, ErrInvalid
	}
	var l Link
	var o, s sql.NullInt64
	var expires string
	var used sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, officer_id, staff_id, next, expires_at, used_at FROM sign_in_links WHERE token_hash = ?`,
		hash(tok)).Scan(&l.ID, &o, &s, &l.Next, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrInvalid
	}
	if err != nil {
		return Link{}, err
	}
	l.Person = refOf(o, s)
	if l.ExpiresAt, err = parseTime(expires); err != nil {
		return Link{}, err
	}
	switch {
	case used.Valid:
		return l, ErrUsed
	case !now.Before(l.ExpiresAt):
		return l, ErrExpired
	}
	return l, nil
}

// ConsumeLink uses up a link and, with it, every other unused link the
// same person was sent, so only one sign-in comes from a burst of
// requests. Call it in the transaction that starts the session. Of two
// concurrent calls exactly one succeeds; the other gets ErrUsed.
func ConsumeLink(ctx context.Context, tx *sql.Tx, tok string, now time.Time) (Link, error) {
	l, err := LookupLink(ctx, tx, tok, now)
	if err != nil {
		return l, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE sign_in_links SET used_at = ?
		WHERE id = ? AND used_at IS NULL AND expires_at > ?`, fmtTime(now), l.ID, fmtTime(now))
	if err != nil {
		return l, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return l, ErrUsed
	}
	_, err = tx.ExecContext(ctx, `UPDATE sign_in_links SET used_at = ? WHERE `+holder(l.Person)+` = ? AND used_at IS NULL`,
		fmtTime(now), l.Person.ID)
	return l, err
}
