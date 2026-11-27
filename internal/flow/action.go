// Package flow ties the pieces together: publishing a lineup, and the
// confirm and release actions behind emailed links.
package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/token"
)

// View is what a link's page shows. Err explains a link that can't be
// used (token.ErrUsed, token.ErrExpired, …); Token and the details are
// filled in whenever the token is recognized.
type View struct {
	Token      token.Token
	Assignment lineup.Assignment
	Service    lineup.Service
	Officer    officer.Officer
	Err        error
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
	v, err := details(ctx, d, tok)
	v.Err = terr
	return v, err
}

func details(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, tok token.Token) (View, error) {
	v := View{Token: tok}
	var err error
	if v.Assignment, err = lineup.GetAssignment(ctx, q, tok.AssignmentID); err != nil {
		return v, err
	}
	if v.Service, err = lineup.GetService(ctx, q, v.Assignment.ServiceID); err != nil {
		return v, err
	}
	if v.Officer, err = officer.Get(ctx, q, tok.OfficerID); err != nil {
		return v, err
	}
	return v, nil
}

// Apply carries out a link's action when its form is submitted. The
// token is used up in the same transaction as the change, so it is used
// if and only if the change is made, and a link can act only once
// (ACC-5). Releasing also switches off the man's other links for that
// position and queues his release confirmation (ACC-5).
//
// Errors: token errors (token.ErrUsed, …) and lineup errors
// (lineup.ErrNotHolder, lineup.ErrBadState, …). On any error nothing
// changes.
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
		// Deactivation revokes tokens (OFF-3, not built yet); refuse anyway.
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
	default:
		err = fmt.Errorf("flow: unknown action %q", tok.Action)
	}
	if err != nil {
		return View{Token: tok, Err: err}, err
	}

	v, err := details(ctx, tx, tok)
	if err != nil {
		return v, err
	}
	return v, tx.Commit()
}

// afterRelease runs inside the release transaction.
func afterRelease(ctx context.Context, tx *sql.Tx, tok token.Token, now time.Time) error {
	if err := token.RevokeAssignment(ctx, tx, tok.AssignmentID, tok.OfficerID, now); err != nil {
		return err
	}
	_, err := notice.EnqueueReleased(ctx, tx, tok.AssignmentID, tok.OfficerID, tok.ID, now)
	return err
}
