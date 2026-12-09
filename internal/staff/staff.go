// Package staff manages people who use Lineup but aren't officers, such
// as the pastoral assistants (viewers) and a non-officer administrator
// (SPEC §4). Lineup keeps only their name, email and active flag
// (OFF-1, NFR-4). Staff can never serve: assignments, rosters, standby
// and link tokens refer to officers only (OFF-9).
package staff

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/officer"
)

// Staff is one staff member.
type Staff struct {
	ID     int64
	Name   string
	Active bool
	Email  string
	// When the email was deleted after leaving (REC-3); empty otherwise.
	ContactDeleted string
	// Set when SES reported a bounce or complaint (NOT-9); see
	// officer.Officer.
	EmailStopped   string
	EmailStoppedAt string
}

// ErrNotFound is returned when no staff member matches.
var ErrNotFound = errors.New("staff member not found")

// Check returns what's wrong with a staff member's fields, by field
// name (name, email); it is empty when all is well.
func (s Staff) Check() check.Problems {
	p := check.Problems{}
	if strings.TrimSpace(s.Name) == "" {
		p.Add("name", "Enter a name.")
	}
	if !officer.ValidEmail(s.Email) {
		p.Add("email", "Enter an email address, such as name@example.org.")
	}
	return p
}

// Validate checks a staff member's fields before they are stored. The
// error is a *check.Error naming each problem.
func (s Staff) Validate() error {
	if err := s.Check().Err(); err != nil {
		return fmt.Errorf("%s: %w", s.Name, err)
	}
	return nil
}

var errEmailTaken = check.Field("email", "Someone else already uses this email address.")

func tidy(s Staff) (Staff, error) {
	s.Name, s.Email = strings.TrimSpace(s.Name), strings.TrimSpace(s.Email)
	return s, s.Validate()
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Create validates and stores a new staff member, returning it with its
// ID. An email address someone else uses, officer or staff, is refused
// with a *check.Error, as are invalid fields.
func Create(ctx context.Context, q Querier, s Staff) (Staff, error) {
	s, err := tidy(s)
	if err != nil {
		return s, err
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO staff (name, active, email) VALUES (?, ?, ?)`, s.Name, s.Active, s.Email)
	if officer.EmailTaken(err) {
		return s, fmt.Errorf("create staff %s: %w", s.Name, errEmailTaken)
	}
	if err != nil {
		return s, fmt.Errorf("create staff %s: %w", s.Name, err)
	}
	s.ID, err = res.LastInsertId()
	return s, err
}

// Update stores a staff member's name and email, validated as for
// Create, and returns the record as stored.
func Update(ctx context.Context, q Querier, s Staff) (Staff, error) {
	s, err := tidy(s)
	if err != nil {
		return s, err
	}
	res, err := q.ExecContext(ctx, `UPDATE staff SET name = ?, email = ? WHERE id = ?`, s.Name, s.Email, s.ID)
	if officer.EmailTaken(err) {
		return s, fmt.Errorf("update staff %s: %w", s.Name, errEmailTaken)
	}
	if err != nil {
		return s, fmt.Errorf("update staff %s: %w", s.Name, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s, ErrNotFound
	}
	return Get(ctx, q, s.ID)
}

// SetActive activates or deactivates a staff member. The database
// refuses to deactivate the last active administrator (ACC-3), stamps
// when he was deactivated (REC-3) and clears it on reactivating, which
// needs an email first once his was deleted (officer.ErrNoEmail).
func SetActive(ctx context.Context, q Querier, id int64, active bool) error {
	if active {
		var noEmail bool
		err := q.QueryRowContext(ctx, `SELECT email IS NULL FROM staff WHERE id = ?`, id).Scan(&noEmail)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if noEmail {
			return officer.ErrNoEmail
		}
	}
	res, err := q.ExecContext(ctx, `UPDATE staff SET active = ? WHERE id = ?`, active, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const selectCols = `SELECT id, name, active, coalesce(email, ''), coalesce(contact_deleted_at, ''),
	coalesce(email_stopped, ''), coalesce(email_stopped_at, '') FROM staff`

// Get returns one staff member by ID.
func Get(ctx context.Context, q Querier, id int64) (Staff, error) {
	return scanOne(q.QueryRowContext(ctx, selectCols+` WHERE id = ?`, id))
}

// ByName returns the staff member with exactly this name.
func ByName(ctx context.Context, q Querier, name string) (Staff, error) {
	return scanOne(q.QueryRowContext(ctx, selectCols+` WHERE name = ?`, name))
}

// List returns all staff ordered by name.
func List(ctx context.Context, q Querier) ([]Staff, error) {
	rows, err := q.QueryContext(ctx, selectCols+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ss []Staff
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, err
		}
		ss = append(ss, s)
	}
	return ss, rows.Err()
}

// ResumeEmail lets email go to a staff member again after a bounce or
// a complaint stopped it (NOT-9). It returns false if it wasn't stopped.
func ResumeEmail(ctx context.Context, q Querier, id int64) (bool, error) {
	res, err := q.ExecContext(ctx, `UPDATE staff SET email_stopped = NULL, email_stopped_at = NULL
		WHERE id = ? AND email_stopped IS NOT NULL`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func scan(r interface{ Scan(...any) error }) (Staff, error) {
	var s Staff
	err := r.Scan(&s.ID, &s.Name, &s.Active, &s.Email, &s.ContactDeleted, &s.EmailStopped, &s.EmailStoppedAt)
	return s, err
}

func scanOne(r *sql.Row) (Staff, error) {
	s, err := scan(r)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}
