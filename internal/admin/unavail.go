package admin

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// UnavailableNeedsConfirm is returned, with nothing changed, when marking
// an officer unavailable would release a published position or take him
// off a standby list (OFF-8). Add it again with confirm set to go ahead.
type UnavailableNeedsConfirm struct{ Preview flow.Unavailability }

func (e *UnavailableNeedsConfirm) Error() string {
	return fmt.Sprintf("admin: marking %s unavailable releases %d published positions and %d standby places; confirm it",
		e.Preview.Officer.Name, len(e.Preview.Published()), len(e.Preview.Standby))
}

// AddUnavailability marks an officer unavailable (OFF-7) and carries it
// out (OFF-8, GEN-2; see flow.ApplyUnavailable), with its audit entry
// (ACC-8). A refused entry comes back as a *check.Error. If it would
// change anything someone has been told of, it returns
// *UnavailableNeedsConfirm unless confirm is set, and nothing changes.
func AddUnavailability(ctx context.Context, d *sql.DB, a Actor, e unavail.Entry, confirm bool, now time.Time) (flow.Unavailability, error) {
	var u flow.Unavailability
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if e, err = unavail.Add(ctx, tx, e, a.By, today(now), now); err != nil {
			return err
		}
		if u, err = flow.ApplyUnavailable(ctx, tx, e, a.By, now); err != nil {
			return err
		}
		if u.NeedsConfirm() && !confirm {
			return &UnavailableNeedsConfirm{Preview: u}
		}
		return a.record(ctx, tx, audit.Officer, e.OfficerID, u.Officer.Name, "add unavailability",
			e.Summary()+"; "+u.Summary(), now)
	})
	return u, err
}

// RemoveUnavailability deletes an unavailability entry and puts the
// officer back in the drafts it covered where his place is still open
// (GEN-2), with its audit entry (ACC-8). Published lineups are left as
// they are.
func RemoveUnavailability(ctx context.Context, d *sql.DB, a Actor, id int64, now time.Time) ([]flow.Restored, error) {
	var back []flow.Restored
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		e, err := unavail.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := unavail.Remove(ctx, tx, id); err != nil {
			return err
		}
		if back, err = flow.RestoreUnavailable(ctx, tx, e, a.By, now); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Officer, e.OfficerID, e.Name, "remove unavailability",
			fmt.Sprintf("%s; %d draft %s restored", e.Summary(), len(back), plural(len(back), "position", "positions")), now)
	})
	return back, err
}
