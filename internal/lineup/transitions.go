package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
)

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
