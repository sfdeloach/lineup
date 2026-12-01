package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// The administrator's overrides (GEN-6, STB-7, EVE-10): placing a man in
// an open position and removing a man from his. Each change is recorded
// in the lineup's history with the actor (CRC-1, CRC-12), which is kept
// and deleted with the lineup (ACC-8, REC-2). Notices, links and offers
// are the caller's.

var (
	// ErrNotEligible is returned when placing someone who can't serve in
	// the position: not active, or not an RE or deacon (OFF-2, OFF-4;
	// pastors serve in the evening only through the entry, EVE-1).
	ErrNotEligible = errors.New("lineup: only an active elder or deacon can be placed")
	// ErrPastorSpot is returned when removing a pastor from an evening
	// lineup by hand: that is changed through the entry (EVE-1).
	ErrPastorSpot = errors.New("lineup: a pastor's position is changed through the evening entry")
	// ErrEveningDraft is returned when changing a draft evening lineup by
	// hand: it is picked again from the entry and the rotation order until
	// it is published (EVE-3), so hand changes wouldn't last.
	ErrEveningDraft = errors.New("lineup: a draft evening lineup changes only through the entry and the rotation order")
)

// overridable loads an assignment and its service for an override,
// refusing a cancelled service and an evening draft.
func overridable(ctx context.Context, tx *sql.Tx, assignmentID int64) (Assignment, Service, error) {
	a, err := GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, Service{}, err
	}
	s, err := GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, s, err
	}
	switch {
	case s.Status == Cancelled || a.State == Cancelled:
		return a, s, ErrServiceCancelled
	case s.Format == "evening" && s.Status == Draft:
		return a, s, ErrEveningDraft
	}
	return a, s, nil
}

// Place puts an officer in an open position, assigned and unconfirmed,
// by the administrator's override (GEN-6, STB-7, EVE-10). The lineup is
// a morning draft or any published lineup. He must be an active RE or
// deacon (OFF-2, OFF-4), available for the service (OFF-7), and not
// already in it (OFF-5). Whether the service has started is the
// caller's to check.
func Place(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string) (Assignment, error) {
	a, s, err := overridable(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	if a.State != Open {
		return a, ErrFilled
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM officers WHERE id = ? AND office IN ('RE', 'DEACON') AND active = 1`,
		officerID).Scan(&n); err != nil {
		return a, err
	}
	if n == 0 {
		return a, ErrNotEligible
	}
	if away, err := unavail.Unavailable(ctx, tx, officerID, s.Date, s.Slot()); err != nil {
		return a, err
	} else if away {
		return a, unavail.ErrUnavailable
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = ? AND officer_id = ?`,
		s.ID, officerID).Scan(&n); err != nil {
		return a, err
	}
	if n > 0 {
		return a, ErrAlreadyServing
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE assignments SET state = 'assigned', officer_id = ?, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND state = 'open'`, officerID, actor, a.ID)
	if err != nil {
		return a, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return a, ErrFilled
	}
	if err := recordEvent(ctx, tx, a.ID, Open, Assigned, officerID, actor); err != nil {
		return a, err
	}
	return GetAssignment(ctx, tx, a.ID)
}

// Remove takes the holder out of a position by the administrator's
// override, opening it (GEN-6). It returns the assignment as it was, so
// the caller knows who was removed. A pastor's evening position is
// refused (ErrPastorSpot). Whether the service has started is the
// caller's to check.
func Remove(ctx context.Context, tx *sql.Tx, assignmentID int64, actor string) (Assignment, error) {
	a, s, err := overridable(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	if a.State != Assigned && a.State != Confirmed {
		return a, fmt.Errorf("%w: %s is %s", ErrBadState, a.Position.Code, a.State)
	}
	if s.Format == "evening" {
		h, err := holderOf(ctx, tx, a)
		if err != nil {
			return a, err
		}
		if h.TE {
			return a, ErrPastorSpot
		}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE assignments SET state = 'open', officer_id = NULL, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND officer_id = ? AND state = ?`, actor, a.ID, a.OfficerID, a.State)
	if err != nil {
		return a, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return a, fmt.Errorf("lineup: %s changed while being changed", a.Position.Code)
	}
	if err := recordEvent(ctx, tx, a.ID, a.State, Open, a.OfficerID, actor); err != nil {
		return a, err
	}
	return a, nil
}

// Event is one change in a position's history (CRC-1, CRC-12).
type Event struct {
	At        time.Time
	From, To  string // states; From is "" when the position was created
	OfficerID int64  // the man concerned; 0 if none
	Name      string // his name, if known
	Actor     string // who made the change, e.g. "admin-ui", "officer:3", "system"
}

// History returns a position's changes, oldest first.
func History(ctx context.Context, q roster.Querier, assignmentID int64) ([]Event, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT e.at, coalesce(e.from_state, ''), e.to_state, coalesce(e.officer_id, 0), coalesce(o.name, ''), e.actor
		FROM assignment_events e LEFT JOIN officers o ON o.id = e.officer_id
		WHERE e.assignment_id = ? ORDER BY e.id`, assignmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at string
		if err := rows.Scan(&at, &e.From, &e.To, &e.OfficerID, &e.Name, &e.Actor); err != nil {
			return nil, err
		}
		e.At, _ = time.Parse("2006-01-02T15:04:05Z", at)
		out = append(out, e)
	}
	return out, rows.Err()
}
