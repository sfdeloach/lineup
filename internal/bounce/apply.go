package bounce

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/person"
)

const stamp = "2006-01-02T15:04:05Z"

// Result says what Apply did.
type Result struct {
	Matched  bool       // a sent message has this ID
	Applied  bool       // the report was new for it (false for a repeat)
	OutboxID int64      // the message, when matched
	To       person.Ref // its recipient, when matched
	Stopped  bool       // email to the recipient was stopped by this report
}

// Apply records a report on the sent message it names, in one
// transaction (NOT-9). The alert follows on the next sweep, since the
// row is reported and not yet alerted. A report already recorded on
// that message changes nothing, so a repeated post is harmless.
//
// A permanent bounce or a complaint also stops email to the person
// (unless already stopped), recorded in the audit log by "system" — but
// only while he still has the address reported, so a late report about
// an address the administrator has since replaced doesn't stop the new
// one.
func Apply(ctx context.Context, d *sql.DB, r Report, now time.Time) (Result, error) {
	var res Result
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	var officerID, staffID sql.NullInt64
	var already sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT id, officer_id, staff_id, report FROM outbox
		WHERE provider_message_id = ? AND status = 'sent' ORDER BY id LIMIT 1`, r.MessageID).
		Scan(&res.OutboxID, &officerID, &staffID, &already)
	if errors.Is(err, sql.ErrNoRows) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	res.Matched = true
	if officerID.Valid {
		res.To = person.OfficerRef(officerID.Int64)
	} else {
		res.To = person.StaffRef(staffID.Int64)
	}
	if already.Valid {
		return res, nil
	}
	at := now.UTC().Format(stamp)
	if _, err := tx.ExecContext(ctx, `UPDATE outbox SET report = ?, reported_at = ? WHERE id = ?`,
		r.Kind, at, res.OutboxID); err != nil {
		return res, err
	}
	res.Applied = true

	if r.Kind == Bounce || r.Kind == Complaint {
		p, err := person.Lookup(ctx, tx, res.To)
		if err != nil && !errors.Is(err, person.ErrNotFound) {
			return res, err
		}
		if err == nil && p.EmailStopped == "" && p.Email != "" && r.names(p.Email) {
			table, kind := "officers", audit.Officer
			if res.To.Kind == person.Staff {
				table, kind = "staff", audit.Staff
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET email_stopped = ?, email_stopped_at = ?
				WHERE id = ? AND email_stopped IS NULL`, r.Kind, at, res.To.ID); err != nil {
				return res, err
			}
			why := "after a bounce (NOT-9)"
			if r.Kind == Complaint {
				why = "after a spam complaint (NOT-9)"
			}
			if err := audit.Record(ctx, tx, audit.Entry{At: now, Actor: "system", Kind: kind,
				SubjectID: res.To.ID, Subject: p.Name, Action: "stop email", Detail: why}); err != nil {
				return res, err
			}
			res.Stopped = true
		}
	}
	return res, tx.Commit()
}

// names reports whether the report is about this address. Every message
// has one recipient (NOT-6), so a report listing no one is about him.
func (r Report) names(email string) bool {
	if len(r.recipients) == 0 {
		return true
	}
	for _, a := range r.recipients {
		if addr, err := mail.ParseAddress(a); err == nil {
			a = addr.Address
		}
		if strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(email)) {
			return true
		}
	}
	return false
}
