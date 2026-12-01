// Package audit keeps the 12-month audit log (ACC-8): who changed
// people, roles, the day-of lead, base rosters, the calendar or
// settings, on whose behalf, when and
// what. Entries name people by ID and name and never hold contact
// details: Diff records an email or mobile change as changed, without
// its values. Changes to a lineup are kept with the lineup (REC-2).
package audit

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Subject kinds.
const (
	Officer   = "officer"
	Staff     = "staff"
	Role      = "role"
	DayOfLead = "day_of_lead"
	Setting   = "setting"
	Roster    = "roster"   // a base roster or an RE's home position (OFF-5)
	Calendar  = "calendar" // Ligonier Sunday or a single-date change (CAL-3, CAL-4)
	Evening   = "evening"  // an evening service's preacher and TEs present (EVE-1)
	Rotation  = "rotation" // the evening rotation order (EVE-5, EVE-10)
	Guide     = "guide"    // a position guide part (GEN-9); never its text
)

const stamp = "2006-01-02T15:04:05Z"

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Entry is one change.
type Entry struct {
	ID         int64
	At         time.Time // defaults to now
	Actor      string    // officer:N, staff:N, cli, admin-ui, system
	OnBehalfOf string    // empty when the actor acted for himself
	Kind       string    // what was changed: Officer, Staff, Role, ...
	SubjectID  int64     // its ID, 0 for a setting
	Subject    string    // its name: a person's name or a setting's key
	Action     string    // e.g. "create", "update", "deactivate", "grant admin"
	Detail     string    // what changed, from Diff; never contact details
}

// Record adds an entry. Call it in the same transaction as the change,
// so a change is logged if and only if it is made.
func Record(ctx context.Context, q Querier, e Entry) error {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	if e.Actor == "" || e.Kind == "" || e.Action == "" {
		return fmt.Errorf("audit: entry needs an actor, a kind and an action: %+v", e)
	}
	var behalf any
	if e.OnBehalfOf != "" {
		behalf = e.OnBehalfOf
	}
	var id any
	if e.SubjectID != 0 {
		id = e.SubjectID
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO audit_log (at, actor, on_behalf_of, subject_kind, subject_id, subject_name, action, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UTC().Format(stamp), e.Actor, behalf, e.Kind, id, e.Subject, e.Action, e.Detail)
	if err != nil {
		return fmt.Errorf("audit: record: %w", err)
	}
	return nil
}

// List returns the latest entries, newest first, at most limit.
func List(ctx context.Context, q Querier, limit int) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, at, actor, coalesce(on_behalf_of, ''), subject_kind, coalesce(subject_id, 0),
		       subject_name, action, detail
		FROM audit_log ORDER BY at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var es []Entry
	for rows.Next() {
		var e Entry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.OnBehalfOf, &e.Kind, &e.SubjectID,
			&e.Subject, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		e.At, _ = time.Parse(stamp, at)
		es = append(es, e)
	}
	return es, rows.Err()
}

// Prune deletes entries older than months before now (ACC-8),
// returning how many went.
func Prune(ctx context.Context, q Querier, months int, now time.Time) (int64, error) {
	if months < 1 {
		return 0, fmt.Errorf("audit: keep at least 1 month, not %d", months)
	}
	cut := now.UTC().AddDate(0, -months, 0)
	res, err := q.ExecContext(ctx, `DELETE FROM audit_log WHERE at < ?`, cut.Format(stamp))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Field is one field of a change.
type Field struct {
	Name     string
	Old, New string
	// Contact marks an email or mobile: Diff says it changed, never what
	// it was or became (ACC-8, ACC-7).
	Contact bool
}

// Diff describes the fields that changed, e.g.
// "name: Deacon Baker → Deacon Barker; email changed". Fields that are
// the same are left out; it is empty when nothing changed.
func Diff(fs ...Field) string {
	var parts []string
	for _, f := range fs {
		switch {
		case f.Old == f.New:
		case f.Contact && f.New == "":
			parts = append(parts, f.Name+" removed")
		case f.Contact && f.Old == "":
			parts = append(parts, f.Name+" added")
		case f.Contact:
			parts = append(parts, f.Name+" changed")
		default:
			parts = append(parts, fmt.Sprintf("%s: %s → %s", f.Name, show(f.Old), show(f.New)))
		}
	}
	return strings.Join(parts, "; ")
}

func show(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
