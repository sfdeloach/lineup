package admin

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/settings"
)

// The administrator's lineup overrides (GEN-6, STB-7, EVE-10). Like every
// lineup change they are recorded with the lineup (assignment history,
// CRC-12), which is deleted with it (ACC-8, REC-2), not in the audit log.

// OverrideNeedsConfirm is returned, with nothing changed, when removing
// or replacing a man in a published lineup: he is told, and the
// administrator sees that first. Call again with confirm set.
type OverrideNeedsConfirm struct{ Override flow.Override }

func (e *OverrideNeedsConfirm) Error() string {
	return fmt.Sprintf("admin: removing a man from %s in a published lineup; confirm it", e.Override.Position)
}

// PlaceOfficer puts an officer in an open position (flow.Place), such as
// a standby man moved in (STB-7).
func PlaceOfficer(ctx context.Context, d *sql.DB, a Actor, assignmentID, officerID int64, now time.Time) (flow.Override, error) {
	var ov flow.Override
	err := inTx(ctx, d, func(tx *sql.Tx) (err error) {
		ov, err = flow.Place(ctx, tx, assignmentID, officerID, a.By, now)
		return err
	})
	return ov, err
}

// RemoveOfficer takes the holder out of a position, putting replacementID
// in it if not 0 (flow.Remove). In a published lineup it returns
// *OverrideNeedsConfirm unless confirm is set, worked out and rolled
// back, so nothing changes until he confirms.
func RemoveOfficer(ctx context.Context, d *sql.DB, a Actor, assignmentID, replacementID int64, confirm bool, now time.Time) (flow.Override, error) {
	var ov flow.Override
	err := inTx(ctx, d, func(tx *sql.Tx) (err error) {
		if ov, err = flow.Remove(ctx, tx, assignmentID, replacementID, a.By, now); err != nil {
			return err
		}
		if ov.Service.Status == lineup.Published && !confirm {
			return &OverrideNeedsConfirm{Override: ov}
		}
		return nil
	})
	return ov, err
}

// LeadMove is a change from the day-of view (flow.LeadMove, DAY-3), by
// the day-of lead or an administrator. Before the service day, removing
// or replacing a man returns *OverrideNeedsConfirm unless confirm is set,
// worked out and rolled back, as RemoveOfficer does; on the day it is
// made at once.
func LeadMove(ctx context.Context, d *sql.DB, a Actor, assignmentID, officerID int64, confirm bool, now time.Time) (flow.Override, error) {
	var ov flow.Override
	err := inTx(ctx, d, func(tx *sql.Tx) (err error) {
		if ov, err = flow.LeadMove(ctx, tx, assignmentID, officerID, a.By, now); err != nil {
			return err
		}
		if !ov.Day && ov.Removed != "" && !confirm {
			return &OverrideNeedsConfirm{Override: ov}
		}
		return nil
	})
	return ov, err
}

// ConfirmFor marks a man confirmed on his behalf (flow.ConfirmFor).
func ConfirmFor(ctx context.Context, d *sql.DB, a Actor, assignmentID int64, now time.Time) (flow.Override, error) {
	var ov flow.Override
	err := inTx(ctx, d, func(tx *sql.Tx) (err error) {
		ov, err = flow.ConfirmFor(ctx, tx, assignmentID, a.By, now)
		return err
	})
	return ov, err
}

// AckAlert marks one open alert seen (NFR-10). The alert keeps who and
// when; alerts aren't in the audit log.
func AckAlert(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) error {
	return alert.Ack(ctx, d, id, a.By, now)
}

// AckAlertKind marks every open alert of one kind seen. It returns how
// many.
func AckAlertKind(ctx context.Context, d *sql.DB, a Actor, kind string, now time.Time) (int, error) {
	return alert.AckKind(ctx, d, kind, a.By, now)
}

// SaveSettings changes several settings together, all or none
// (settings.SetMany, CAL-8): each change is in the audit log (ACC-8). A
// refused value is a *settings.Problem naming its key.
func SaveSettings(ctx context.Context, d *sql.DB, a Actor, values map[string]string) ([]string, error) {
	return settings.SetMany(ctx, d, values, a.By)
}

// SetPaused turns the switch that holds every outgoing message on or off
// (NFR-9), with its audit entry.
func SetPaused(ctx context.Context, d *sql.DB, a Actor, paused bool) error {
	return settings.SetPaused(ctx, d, paused, a.By)
}
