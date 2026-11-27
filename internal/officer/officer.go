// Package officer manages Lineup's own officer list (OFF-1).
package officer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
)

// Office is an officer's office.
type Office string

const (
	TE     Office = "TE"     // teaching elder (pastor)
	RE     Office = "RE"     // ruling elder
	Deacon Office = "DEACON" // deacon
)

// Officer is one officer. Team is "A" or "B" for deacons and empty otherwise.
type Officer struct {
	ID     int64
	Name   string
	Office Office
	Team   string
	Active bool
	Email  string
}

// ErrNotFound is returned when no officer matches.
var ErrNotFound = errors.New("officer not found")

// Validate checks an officer's fields before they are stored.
func (o Officer) Validate() error {
	if strings.TrimSpace(o.Name) == "" {
		return errors.New("name is required")
	}
	switch o.Office {
	case TE, RE:
		if o.Team != "" {
			return fmt.Errorf("%s: only deacons have a team", o.Name)
		}
	case Deacon:
		if o.Team != "A" && o.Team != "B" {
			return fmt.Errorf("%s: deacon team must be A or B", o.Name)
		}
	default:
		return fmt.Errorf("%s: office must be TE, RE or DEACON", o.Name)
	}
	a, err := mail.ParseAddress(o.Email)
	if err != nil || a.Address != o.Email || a.Name != "" {
		return fmt.Errorf("%s: invalid email address", o.Name)
	}
	return nil
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Create validates and stores a new officer, returning it with its ID.
func Create(ctx context.Context, q Querier, o Officer) (Officer, error) {
	if err := o.Validate(); err != nil {
		return o, err
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO officers (name, office, team, active, email) VALUES (?, ?, ?, ?, ?)`,
		o.Name, string(o.Office), nullable(o.Team), o.Active, o.Email)
	if err != nil {
		return o, fmt.Errorf("create officer %s: %w", o.Name, err)
	}
	o.ID, err = res.LastInsertId()
	return o, err
}

// SetActive activates or deactivates an officer. The full deactivation
// flow (OFF-3) is not built yet.
func SetActive(ctx context.Context, q Querier, id int64, active bool) error {
	res, err := q.ExecContext(ctx, `UPDATE officers SET active = ? WHERE id = ?`, active, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const selectCols = `SELECT id, name, office, coalesce(team, ''), active, email FROM officers`

// Get returns one officer by ID.
func Get(ctx context.Context, q Querier, id int64) (Officer, error) {
	return scanOne(q.QueryRowContext(ctx, selectCols+` WHERE id = ?`, id))
}

// ByName returns the officer with exactly this name.
func ByName(ctx context.Context, q Querier, name string) (Officer, error) {
	return scanOne(q.QueryRowContext(ctx, selectCols+` WHERE name = ?`, name))
}

// List returns all officers ordered by name.
func List(ctx context.Context, q Querier) ([]Officer, error) {
	rows, err := q.QueryContext(ctx, selectCols+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var os []Officer
	for rows.Next() {
		o, err := scan(rows)
		if err != nil {
			return nil, err
		}
		os = append(os, o)
	}
	return os, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scan(s scanner) (Officer, error) {
	var o Officer
	var office string
	err := s.Scan(&o.ID, &o.Name, &office, &o.Team, &o.Active, &o.Email)
	o.Office = Office(office)
	return o, err
}

func scanOne(r *sql.Row) (Officer, error) {
	o, err := scan(r)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
