// Package flow ties the pieces together: publishing a lineup, and the
// actions behind emailed links: confirm, release, claim, and standby
// sign-up and withdraw.
package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// View is what a link's page shows. Err explains a link that can't be
// used (token.ErrUsed, token.ErrExpired, …); Token and the details are
// filled in whenever the token is recognized. Assignment is empty for a
// standby link, which is about a whole service.
type View struct {
	Token      token.Token
	Assignment lineup.Assignment
	Service    lineup.Service
	Officer    officer.Officer
	OnStandby  bool // the officer is on the service's standby list now
	// CanStandby says he could join the service's standby list now; a
	// late claimer is offered that instead (CRC-8, STB-1).
	CanStandby bool

	// CallLead is the day-of lead to phone, set only under the narrow
	// ACC-7 exception (CRC-7): on the officer's own release link, for a
	// release made after the deadline, until the service starts, and only
	// when the lead is someone else with a mobile number.
	CallLead *person.Person
	// LateRelease is set when the officer released this position by
	// this link after the deadline (CRC-7).
	LateRelease bool
	Err         error
}

// Peek looks up a link for display. It never changes anything: opening
// a link, including by an email scanner, is always safe (ACC-5).
func Peek(ctx context.Context, d *sql.DB, s string, now time.Time) (View, error) {
	tok, terr := token.Lookup(ctx, d, s, now)
	if errors.Is(terr, token.ErrInvalid) {
		return View{Err: terr}, nil
	}
	if terr != nil && tok.ID == 0 {
		return View{}, terr // database error
	}
	v, err := details(ctx, d, tok, now)
	v.Err = terr
	return v, err
}

func details(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, tok token.Token, now time.Time) (View, error) {
	v := View{Token: tok}
	var err error
	if tok.AssignmentID != 0 {
		if v.Assignment, err = lineup.GetAssignment(ctx, q, tok.AssignmentID); err != nil {
			return v, err
		}
	}
	if v.Service, err = lineup.GetService(ctx, q, tok.ServiceID); err != nil {
		return v, err
	}
	if v.Officer, err = officer.Get(ctx, q, tok.OfficerID); err != nil {
		return v, err
	}
	if v.OnStandby, err = standby.On(ctx, q, tok.ServiceID, tok.OfficerID); err != nil {
		return v, err
	}
	if tok.Action == token.Claim {
		err := standby.CanJoin(ctx, q, v.Service, v.Officer, now)
		v.CanStandby = err == nil
	}
	if v.CallLead, v.LateRelease, err = callLead(ctx, q, tok, v.Service); err != nil {
		return v, err
	}
	if starts, err := v.Service.StartsAt(); err != nil || !now.Before(starts) {
		v.CallLead = nil // the exception ends when the service starts (ACC-7)
	}
	return v, nil
}

// Apply carries out a link's action when its form is submitted. The
// token is used up in the same transaction as the change, so it is used
// if and only if the change is made, and a link can act only once
// (ACC-5). Releasing also switches off the man's other links for that
// position and queues his release confirmation (ACC-5).
//
// Joining standby queues his confirmation with a withdraw link (STB-2).
//
// Errors: token errors (token.ErrUsed, …), lineup errors
// (lineup.ErrNotHolder, lineup.ErrBadState, …) and standby errors
// (standby.ErrFull, …). On any error nothing changes and the token stays
// unused, so a full standby list can be tried again later.
func Apply(ctx context.Context, d *sql.DB, s string, now time.Time) (View, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()

	tok, err := token.Consume(ctx, tx, s, now)
	if err != nil {
		return View{Token: tok, Err: err}, err
	}
	o, err := officer.Get(ctx, tx, tok.OfficerID)
	if err != nil {
		return View{Token: tok}, err
	}
	if !o.Active {
		// Deactivation revokes his links (OFF-3); refuse any left anyway.
		return View{Token: tok, Err: token.ErrRevoked}, token.ErrRevoked
	}

	actor := lineup.OfficerActor(tok.OfficerID)
	switch tok.Action {
	case token.Confirm:
		_, err = lineup.Confirm(ctx, tx, tok.AssignmentID, tok.OfficerID, actor)
	case token.Release:
		if _, err = lineup.Release(ctx, tx, tok.AssignmentID, tok.OfficerID, actor); err == nil {
			err = afterRelease(ctx, tx, tok, now)
		}
	case token.Claim:
		_, err = Claim(ctx, tx, tok.AssignmentID, tok.OfficerID, tok.ID, now)
	case token.StandbyJoin:
		err = joinByLink(ctx, tx, tok, now)
	case token.StandbyWithdraw:
		err = withdraw(ctx, tx, tok)
	default:
		err = fmt.Errorf("flow: unknown action %q", tok.Action)
	}
	if err != nil {
		return View{Token: tok, Err: err}, err
	}

	v, err := details(ctx, tx, tok, now)
	if err != nil {
		return v, err
	}
	return v, tx.Commit()
}

// StandbyInstead uses an unused claim link for a position someone else
// has filled to put its officer on that service's standby list instead
// (CRC-8, STB-1; the one stretch of ACC-5's one action per link). The
// link is used up. Errors as for Apply: lineup.ErrBadState if the
// position is still open (he should claim it), standby errors otherwise.
func StandbyInstead(ctx context.Context, d *sql.DB, s string, now time.Time) (View, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()
	tok, err := token.Consume(ctx, tx, s, now)
	if err != nil {
		return View{Token: tok, Err: err}, err
	}
	if tok.Action != token.Claim {
		return View{Token: tok, Err: token.ErrInvalid}, token.ErrInvalid
	}
	a, err := lineup.GetAssignment(ctx, tx, tok.AssignmentID)
	if err != nil {
		return View{Token: tok}, err
	}
	if a.State == lineup.Open {
		return View{Token: tok, Err: lineup.ErrBadState}, lineup.ErrBadState
	}
	if err := joinByLink(ctx, tx, tok, now); err != nil {
		return View{Token: tok, Err: err}, err
	}
	v, err := details(ctx, tx, tok, now)
	if err != nil {
		return v, err
	}
	return v, tx.Commit()
}

// joinStandby puts a man on standby (STB-1), confirms it with his
// withdraw link (STB-2), and offers him any position in the service
// already being offered (STB-5).
// tell queues his confirmation, with a send key unique to this sign-up.
func joinStandby(ctx context.Context, tx *sql.Tx, serviceID, officerID int64, now time.Time, tell func() error) error {
	if err := standby.Join(ctx, tx, serviceID, officerID, now); err != nil {
		return err
	}
	if err := tell(); err != nil {
		return err
	}
	_, err := offer.OfferNewStandby(ctx, tx, serviceID, officerID, now)
	return err
}

// joinByLink is joinStandby for a standby or claim link.
func joinByLink(ctx context.Context, tx *sql.Tx, tok token.Token, now time.Time) error {
	return joinStandby(ctx, tx, tok.ServiceID, tok.OfficerID, now, func() error {
		_, err := notice.EnqueueStandbyJoined(ctx, tx, tok.ServiceID, tok.OfficerID, tok.ID, now)
		return err
	})
}

// withdraw takes a man off standby (STB-2), until the service starts.
func withdraw(ctx context.Context, tx *sql.Tx, tok token.Token) error {
	s, err := lineup.GetService(ctx, tx, tok.ServiceID)
	if err != nil {
		return err
	}
	if s.Status == lineup.Cancelled {
		return lineup.ErrServiceCancelled
	}
	return standby.Withdraw(ctx, tx, tok.ServiceID, tok.OfficerID)
}

// afterRelease runs inside the release transaction. Before the deadline
// the position is offered at once, standby first (CRC-3, CRC-4, CRC-5).
// After it, the administrators and the day-of lead are told instead
// (CRC-7).
func afterRelease(ctx context.Context, tx *sql.Tx, tok token.Token, now time.Time) error {
	if err := token.RevokeAssignment(ctx, tx, tok.AssignmentID, tok.OfficerID, now); err != nil {
		return err
	}
	if _, err := notice.EnqueueReleased(ctx, tx, tok.AssignmentID, tok.OfficerID, tok.ID, now); err != nil {
		return err
	}
	s, err := lineup.GetService(ctx, tx, tok.ServiceID)
	if err != nil {
		return err
	}
	late, err := pastDeadline(ctx, tx, s, now)
	if err != nil {
		return err
	}
	if late {
		_, err := notice.EnqueueLate(ctx, tx, tok.AssignmentID, tok.OfficerID, tok.ID, now)
		return err
	}
	_, err = offer.Open(ctx, tx, tok.AssignmentID, tok.OfficerID, now, false)
	if errors.Is(err, offer.ErrClosed) {
		return nil // not published: nobody to offer it to yet
	}
	return err
}

// pastDeadline reports whether a published service's lineup has frozen,
// or its deadline has passed (REC-1).
func pastDeadline(ctx context.Context, q settings.Querier, s lineup.Service, at time.Time) (bool, error) {
	if s.Status != lineup.Published {
		return false, nil
	}
	if s.Frozen() {
		return true, nil
	}
	deadline, err := notice.Deadline(ctx, q, s)
	if err != nil {
		return false, err
	}
	return !at.Before(deadline), nil
}

// callLead reports whether a release link was used after the deadline
// (CRC-7) and, if so, returns the day-of lead for the man releasing to
// phone, only under the CRC-7 exception to ACC-7: his own release link,
// before the service starts, and a lead who is someone else and has a
// mobile. The page is shown at the time of the request, so the lead's
// number is never shown once the service has started (now).
func callLead(ctx context.Context, q settings.Querier, tok token.Token, s lineup.Service) (*person.Person, bool, error) {
	if tok.Action != token.Release || !tok.Used {
		return nil, false, nil
	}
	late, err := pastDeadline(ctx, q, s, tok.UsedAt)
	if err != nil || !late {
		return nil, false, err
	}
	lead, err := dayof.Lead(ctx, q, s.ID)
	if errors.Is(err, dayof.ErrNoLead) {
		return nil, true, nil
	}
	if err != nil {
		return nil, true, err
	}
	if lead.Ref == person.OfficerRef(tok.OfficerID) || lead.Mobile == "" {
		return nil, true, nil
	}
	return &lead, true, nil
}
