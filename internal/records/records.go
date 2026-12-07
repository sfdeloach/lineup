// Package records deletes what Lineup must not keep (REC-2, REC-3). The
// daily sweep calls it with the records_days setting (at most 30), so
// a deletion is also gone from every backup within the following
// records_days (NFR-3).
//
// Only the evening rotation order is kept permanently (EVE-5). The
// audit log has its own retention, audit_months (ACC-8).
package records

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/lineup"
)

const stamp = "2006-01-02T15:04:05Z"

// Pruned counts what Prune deleted.
type Pruned struct {
	Services, Evenings, Messages, Alerts, Backups int64
}

func (p Pruned) String() string {
	return fmt.Sprintf("%d services, %d evening entries, %d messages, %d alerts, %d backup records",
		p.Services, p.Evenings, p.Messages, p.Alerts, p.Backups)
}

// Prune deletes, in one transaction (REC-2):
//
//   - every service whose date is more than days past (in Eastern
//     time), whatever its status: published, cancelled, or a draft
//     never published. With it go its assignments and their history,
//     tokens, openings and offers, standby, check-in marks and jobs
//     (ON DELETE CASCADE);
//   - the evening entry (preacher and TEs present) of a deleted
//     service's occasion, once no service has that occasion;
//   - sent, failed and skipped messages queued more than days ago. A
//     message still queued or held stays: it is sent or skipped first;
//   - alerts raised and seen more than days ago, except the quarterly
//     restore reminder, whose key must outlive its quarter;
//   - backup records more than days old.
func Prune(ctx context.Context, d *sql.DB, days int, now time.Time) (Pruned, error) {
	var p Pruned
	if days < 1 {
		return p, fmt.Errorf("records: keep at least 1 day, not %d", days)
	}
	cutDate := now.In(lineup.Zone).AddDate(0, 0, -days).Format(lineup.DateLayout)
	cut := now.UTC().AddDate(0, 0, -days).Format(stamp)

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()

	// The occasions of the services about to go, for their evening entries.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT occasion FROM services
		WHERE date < ? AND occasion IS NOT NULL`, cutDate)
	if err != nil {
		return p, err
	}
	var occasions []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			rows.Close()
			return p, err
		}
		occasions = append(occasions, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return p, err
	}

	if p.Services, err = exec(ctx, tx, `DELETE FROM services WHERE date < ?`, cutDate); err != nil {
		return p, err
	}
	for _, o := range occasions {
		n, err := exec(ctx, tx, `DELETE FROM evening_entries WHERE occasion = ?
			AND NOT EXISTS (SELECT 1 FROM services WHERE occasion = ?)`, o, o)
		if err != nil {
			return p, err
		}
		p.Evenings += n
	}
	if p.Messages, err = exec(ctx, tx, `DELETE FROM outbox
		WHERE status IN ('sent', 'failed', 'skipped') AND created_at < ?`, cut); err != nil {
		return p, err
	}
	if p.Alerts, err = exec(ctx, tx, `DELETE FROM alerts
		WHERE acknowledged_at IS NOT NULL AND acknowledged_at < ? AND created_at < ?
		AND kind <> ?`, cut, cut, alert.RestoreDue); err != nil {
		return p, err
	}
	if p.Backups, err = exec(ctx, tx, `DELETE FROM backups WHERE finished_at < ?`, cut); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

// ForgetContacts deletes the email and mobile of every officer and
// staff member deactivated more than days ago, with his authenticator
// app and recovery codes, and logs each in the audit log without the
// values (REC-3, ACC-8). His name, office and place in the rotation
// order stay (EVE-5), so the history and a returning RE's place still
// name him. It returns how many people it changed.
func ForgetContacts(ctx context.Context, d *sql.DB, days int, now time.Time) (int, error) {
	if days < 1 {
		return 0, fmt.Errorf("records: keep at least 1 day, not %d", days)
	}
	cut := now.UTC().AddDate(0, 0, -days).Format(stamp)

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	type gone struct {
		kind, table, col string
		id               int64
		name             string
	}
	var people []gone
	for _, k := range []struct{ kind, table, col string }{
		{audit.Officer, "officers", "officer_id"},
		{audit.Staff, "staff", "staff_id"},
	} {
		rows, err := tx.QueryContext(ctx, `SELECT id, name FROM `+k.table+`
			WHERE active = 0 AND contact_deleted_at IS NULL
			AND deactivated_at IS NOT NULL AND deactivated_at < ? ORDER BY id`, cut)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			g := gone{kind: k.kind, table: k.table, col: k.col}
			if err := rows.Scan(&g.id, &g.name); err != nil {
				rows.Close()
				return 0, err
			}
			people = append(people, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}

	at := now.UTC().Format(stamp)
	for _, g := range people {
		set, detail := `email = NULL, contact_deleted_at = ?`, "email: deleted after leaving (REC-3)"
		if g.table == "officers" {
			set = `email = NULL, mobile = NULL, contact_deleted_at = ?`
			detail = "email, mobile: deleted after leaving (REC-3)"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+g.table+` SET `+set+` WHERE id = ?`, at, g.id); err != nil {
			return 0, err
		}
		for _, t := range []string{"totp", "recovery_codes", "sessions", "sign_in_links"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE `+g.col+` = ?`, g.id); err != nil {
				return 0, err
			}
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			At: now, Actor: "system", Kind: g.kind, SubjectID: g.id, Subject: g.name,
			Action: "delete contact details", Detail: detail,
		}); err != nil {
			return 0, err
		}
	}
	return len(people), tx.Commit()
}

func exec(ctx context.Context, tx *sql.Tx, q string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
