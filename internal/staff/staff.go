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
	"net/mail"
	"strings"
)

// Staff is one staff member.
type Staff struct {
	ID     int64
	Name   string
	Active bool
	Email  string
}

// ErrNotFound is returned when no staff member matches.
var ErrNotFound = errors.New("staff member not found")

// Validate checks a staff member's fields before they are stored.
func (s Staff) Validate() error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("name is required")
	}
	a, err := mail.ParseAddress(s.Email)
	if err != nil || a.Address != s.Email || a.Name != "" {
		return fmt.Errorf("%s: invalid email address", s.Name)
	}
	return nil
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Create validates and stores a new staff member, returning it with its
// ID. The database refuses an email address an officer already uses.
func Create(ctx context.Context, q Querier, s Staff) (Staff, error) {
	if err := s.Validate(); err != nil {
		return s, err
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO staff (name, active, email) VALUES (?, ?, ?)`, s.Name, s.Active, s.Email)
	if err != nil {
		return s, fmt.Errorf("create staff %s: %w", s.Name, err)
	}
	s.ID, err = res.LastInsertId()
	return s, err
}

// SetActive activates or deactivates a staff member. The database
// refuses to deactivate the last active administrator (ACC-3).
func SetActive(ctx context.Context, q Querier, id int64, active bool) error {
	res, err := q.ExecContext(ctx, `UPDATE staff SET active = ? WHERE id = ?`, active, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const selectCols = `SELECT id, name, active, email FROM staff`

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

func scan(r interface{ Scan(...any) error }) (Staff, error) {
	var s Staff
	err := r.Scan(&s.ID, &s.Name, &s.Active, &s.Email)
	return s, err
}

func scanOne(r *sql.Row) (Staff, error) {
	s, err := scan(r)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}
