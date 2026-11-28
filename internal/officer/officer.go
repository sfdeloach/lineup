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
	Mobile string // E.164, e.g. "+14075550101"; empty when not given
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
	if o.Mobile != "" {
		if m, err := NormalizeMobile(o.Mobile); err != nil || m != o.Mobile {
			return fmt.Errorf("%s: mobile must be in E.164 form, e.g. +14075550100", o.Name)
		}
	}
	return nil
}

// ErrBadMobile is returned for a mobile number that can't be read.
var ErrBadMobile = errors.New("mobile: want a 10-digit North American number")

// NormalizeMobile checks a mobile number as typed and returns it in
// E.164 form (OFF-1): "(407) 555-0100", "407.555.0100" and
// "+1 407 555 0100" all become "+14075550100". Only North American
// numbers are accepted for now. An empty string stays empty.
func NormalizeMobile(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	plus := strings.HasPrefix(s, "+")
	if plus {
		s = s[1:]
	}
	var digits []byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			digits = append(digits, c)
		case c == ' ' || c == '-' || c == '.' || c == '(' || c == ')':
		default:
			return "", ErrBadMobile
		}
	}
	switch {
	case len(digits) == 11 && digits[0] == '1':
		digits = digits[1:]
	case len(digits) == 10 && !plus:
	default:
		return "", ErrBadMobile
	}
	// Area code and exchange both start with 2–9 (NANP).
	if digits[0] < '2' || digits[3] < '2' {
		return "", ErrBadMobile
	}
	return "+1" + string(digits), nil
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Create validates and stores a new officer, returning it with its ID.
func Create(ctx context.Context, q Querier, o Officer) (Officer, error) {
	m, err := NormalizeMobile(o.Mobile)
	if err != nil {
		return o, fmt.Errorf("%s: %w", o.Name, err)
	}
	o.Mobile = m
	if err := o.Validate(); err != nil {
		return o, err
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO officers (name, office, team, active, email, mobile) VALUES (?, ?, ?, ?, ?, ?)`,
		o.Name, string(o.Office), nullable(o.Team), o.Active, o.Email, nullable(o.Mobile))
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

// SetMobile checks, normalizes and stores an officer's mobile number;
// an empty string removes it.
func SetMobile(ctx context.Context, q Querier, id int64, mobile string) error {
	m, err := NormalizeMobile(mobile)
	if err != nil {
		return err
	}
	res, err := q.ExecContext(ctx, `UPDATE officers SET mobile = ? WHERE id = ?`, nullable(m), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const selectCols = `SELECT id, name, office, coalesce(team, ''), active, email, coalesce(mobile, '') FROM officers`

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
	err := s.Scan(&o.ID, &o.Name, &office, &o.Team, &o.Active, &o.Email, &o.Mobile)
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
