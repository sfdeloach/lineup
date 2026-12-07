package flow

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
)

// BackupGap is how long without a successful backup before the
// administrator is alerted: a nightly backup plus a couple of hours'
// slack (NFR-3, NFR-10).
const BackupGap = 26 * time.Hour

// backupAlerts raises the backup alerts (NFR-3, NFR-10):
//
//   - no successful backup for BackupGap, once any backup has been
//     recorded (a server that has never run `lineup backup` raises
//     nothing here; the outside heartbeat covers a backup that never
//     starts). One alert per last good backup, so it isn't repeated
//     every tick;
//   - each quarter, a reminder to test a restore, keyed by the quarter,
//     once backups are being made (there is nothing to restore before).
func backupAlerts(ctx context.Context, d *sql.DB, now time.Time) error {
	var runs int
	var last sql.NullString
	if err := d.QueryRowContext(ctx, `SELECT count(*), max(CASE WHEN status = 'ok' THEN finished_at END)
		FROM backups`).Scan(&runs, &last); err != nil {
		return err
	}
	if runs == 0 {
		return nil
	}
	missed := !last.Valid
	when, key := "No backup has succeeded yet.", "never"
	if last.Valid {
		t, err := time.Parse(stamp, last.String)
		if err != nil {
			return err
		}
		missed = now.Sub(t) > BackupGap
		when = "The last good backup was made " + t.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm") + "."
		key = last.String
	}
	if missed {
		if _, err := alert.Raise(ctx, d, "backup-missed:"+key, alert.BackupMissed,
			"No nightly backup has succeeded for over a day. "+when+" Check the backup timer on the server.", now); err != nil {
			return err
		}
	}
	local := now.In(lineup.Zone)
	q := (int(local.Month())-1)/3 + 1
	_, err := alert.Raise(ctx, d, fmt.Sprintf("restore-due:%d-Q%d", local.Year(), q), alert.RestoreDue,
		fmt.Sprintf("Test a restore this quarter (Q%d %d): restore last night's backup into a new database with `lineup restore` and check it, as the runbook says. Mark this seen once done.", q, local.Year()), now)
	return err
}
