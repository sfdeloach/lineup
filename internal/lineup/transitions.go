package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/sfdeloach/lineup/internal/roster"
)

var (
	// ErrNotHolder is returned when an officer acts on a position that
	// isn't his.
	ErrNotHolder = errors.New("lineup: this position is not assigned to you")
	// ErrBadState is returned when an assignment's state doesn't allow
	// the change, such as releasing a position that is already open.
	ErrBadState = errors.New("lineup: change not allowed in this state")
	// ErrServiceCancelled is returned for changes to a cancelled service.
	ErrServiceCancelled = errors.New("lineup: service is cancelled")
	// ErrFilled is returned when claiming a position someone else has
	// already taken (CRC-8).
	ErrFilled = errors.New("lineup: this position has been filled")
	// ErrFrozen is returned for a claim after the lineup froze (REC-1).
	ErrFrozen = errors.New("lineup: the lineup is frozen")
	// ErrAlreadyServing is returned when claiming a position in a service
	// the man already serves in (OFF-5).
	ErrAlreadyServing = errors.New("lineup: already serving in this service")
)

// Claim gives an open position to the officer who claims it, confirmed
// (CRC-1: claiming counts as confirming). Of two claims at once, exactly
// one succeeds and the other gets ErrFilled (CRC-8): the update only
// takes a position that is still open. Whether he may claim it (CRC-9,
// OFF-2) and whether the deadline has passed are checked by the caller.
func Claim(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string) (Assignment, error) {
	a, err := GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	s, err := GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, err
	}
	switch {
	case s.Status == Cancelled || a.State == Cancelled:
		return a, ErrServiceCancelled
	case a.State != Open:
		return a, ErrFilled
	case s.Frozen():
		return a, ErrFrozen
	}
	var serving int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = ? AND officer_id = ?`,
		a.ServiceID, officerID).Scan(&serving); err != nil {
		return a, err
	}
	if serving > 0 {
		return a, ErrAlreadyServing
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE assignments
		SET state = 'confirmed', officer_id = ?, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND state = 'open'`, officerID, actor, a.ID)
	if err != nil {
		return a, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return a, ErrFilled
	}
	if err := recordEvent(ctx, tx, a.ID, Open, Confirmed, officerID, actor); err != nil {
		return a, err
	}
	return GetAssignment(ctx, tx, a.ID)
}

// Confirm records that the holder will serve: assigned → confirmed (CRC-1).
// Confirming a position he has already confirmed is ErrBadState, so a
// repeated tap is reported rather than silently accepted.
func Confirm(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string) (Assignment, error) {
	a, err := holderAssignment(ctx, tx, assignmentID, officerID)
	if err != nil {
		return a, err
	}
	if a.State != Assigned {
		return a, fmt.Errorf("%w: %s is %s", ErrBadState, a.Position.Code, a.State)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE assignments
		SET state = 'confirmed', updated_by = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND officer_id = ? AND state = 'assigned'`, actor, a.ID, officerID); err != nil {
		return a, err
	}
	if err := recordEvent(ctx, tx, a.ID, a.State, Confirmed, officerID, actor); err != nil {
		return a, err
	}
	return GetAssignment(ctx, tx, a.ID)
}

// Release gives up the holder's position, confirmed or not: it becomes
// open (CRC-1). Offering it to others (CRC-3/4) is not built yet.
func Release(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string) (Assignment, error) {
	a, err := holderAssignment(ctx, tx, assignmentID, officerID)
	if err != nil {
		return a, err
	}
	if a.State != Assigned && a.State != Confirmed {
		return a, fmt.Errorf("%w: %s is %s", ErrBadState, a.Position.Code, a.State)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE assignments
		SET state = 'open', officer_id = NULL, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND officer_id = ? AND state IN ('assigned', 'confirmed')`, actor, a.ID, officerID); err != nil {
		return a, err
	}
	if err := recordEvent(ctx, tx, a.ID, a.State, Open, officerID, actor); err != nil {
		return a, err
	}
	return GetAssignment(ctx, tx, a.ID)
}

// holderAssignment loads an assignment for a change by its holder,
// inside the caller's write transaction (taken with BEGIN IMMEDIATE, so
// nothing changes it between this read and the update).
func holderAssignment(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64) (Assignment, error) {
	a, err := GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	s, err := GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, err
	}
	if s.Status == Cancelled || a.State == Cancelled {
		return a, ErrServiceCancelled
	}
	if a.OfficerID != officerID {
		return a, ErrNotHolder
	}
	return a, nil
}

// LastEventID returns the ID of a position's latest history row, such as
// the claim just recorded, or 0 if it has none. A position's own rows
// are deleted only with it, so the ID is unique to that change for as
// long as the position exists.
func LastEventID(ctx context.Context, q roster.Querier, assignmentID int64) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM assignment_events WHERE assignment_id = ?`, assignmentID).Scan(&id)
	return id, err
}
