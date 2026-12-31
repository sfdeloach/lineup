// Package officer manages Lineup's own officer list (OFF-1).
package officer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/sfdeloach/lineup/internal/check"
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
	// When his email and mobile were deleted, months after he left
	// (REC-3), as stored (UTC); empty otherwise. Email is then empty.
	ContactDeleted string
	// EmailStopped is "bounce" or "complaint" once SES has reported his
	// address refusing mail or a message marked as spam (NOT-9), and
	// EmailStoppedAt when (UTC, as stored); both empty otherwise.
	EmailStopped   string
	EmailStoppedAt string
}

// ErrNotFound is returned when no officer matches.
var ErrNotFound = errors.New("officer not found")

// ErrNoEmail is returned when reactivating someone whose contact
// details were deleted (REC-3): an email must be entered first.
var ErrNoEmail = errors.New("enter an email address before reactivating: the old one was deleted")

// Check returns what's wrong with an officer's fields, by field name
// (name, office, team, email, mobile); it is empty when all is well.
// Mobile must already be in E.164 form (see NormalizeMobile).
func (o Officer) Check() check.Problems {
	p := check.Problems{}
	if strings.TrimSpace(o.Name) == "" {
		p.Add("name", "Enter his name.")
	}
	switch o.Office {
	case TE, RE:
		if o.Team != "" {
			p.Add("team", "Only deacons have a team.")
		}
	case Deacon:
		if o.Team != "A" && o.Team != "B" {
			p.Add("team", "Choose Team A or Team B.")
		}
	default:
		p.Add("office", "Choose TE, RE or deacon.")
	}
	if !ValidEmail(o.Email) {
		p.Add("email", "Enter an email address, such as name@example.org.")
	}
	if o.Mobile != "" {
		if m, err := NormalizeMobile(o.Mobile); err != nil || m != o.Mobile {
			p.Add("mobile", "Enter a 10-digit number, such as (407) 555-0100, or leave it blank.")
		}
	}
	return p
}

// Validate checks an officer's fields before they are stored. The error
// is a *check.Error naming each problem.
func (o Officer) Validate() error {
	if err := o.Check().Err(); err != nil {
		return fmt.Errorf("%s: %w", o.Name, err)
	}
	return nil
}

// ValidEmail reports whether s is a bare email address whose domain has
// a dot in it, as the database also requires.
func ValidEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return false
	}
	dot := strings.LastIndexByte(s, '.')
	return dot > strings.LastIndexByte(s, '@')+1 && dot < len(s)-1
}

// EmailTaken reports whether err is the database refusing an email
// address someone else already uses, officer or staff (OFF-1).
func EmailTaken(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "email: already used") || strings.Contains(m, "UNIQUE constraint failed: officers.email") ||
		strings.Contains(m, "UNIQUE constraint failed: staff.email")
}

// errEmailTaken is the field problem for an email address already in use.
var errEmailTaken = check.Field("email", "Someone else already uses this email address.")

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

// tidy trims the fields and puts the mobile number in E.164 form.
func tidy(o Officer) (Officer, error) {
	o.Name = strings.TrimSpace(o.Name)
	o.Email = strings.TrimSpace(o.Email)
	if m, err := NormalizeMobile(o.Mobile); err == nil {
		o.Mobile = m
	} // else Check reports it, along with any other problem
	return o, o.Validate()
}

// Create validates and stores a new officer, returning it with its ID.
// Validation errors and an email address already in use are
// *check.Error.
func Create(ctx context.Context, q Querier, o Officer) (Officer, error) {
	o, err := tidy(o)
	if err != nil {
		return o, err
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO officers (name, office, team, active, email, mobile) VALUES (?, ?, ?, ?, ?, ?)`,
		o.Name, string(o.Office), nullable(o.Team), o.Active, o.Email, nullable(o.Mobile))
	if EmailTaken(err) {
		return o, fmt.Errorf("create officer %s: %w", o.Name, errEmailTaken)
	}
	if err != nil {
		return o, fmt.Errorf("create officer %s: %w", o.Name, err)
	}
	o.ID, err = res.LastInsertId()
	return o, err
}

// Update stores an officer's name, office, team, email and mobile,
// validated as for Create, and returns the record as stored. His active
// flag is changed only by SetActive (see OFF-3).
func Update(ctx context.Context, q Querier, o Officer) (Officer, error) {
	o, err := tidy(o)
	if err != nil {
		return o, err
	}
	res, err := q.ExecContext(ctx,
		`UPDATE officers SET name = ?, office = ?, team = ?, email = ?, mobile = ? WHERE id = ?`,
		o.Name, string(o.Office), nullable(o.Team), o.Email, nullable(o.Mobile), o.ID)
	if EmailTaken(err) {
		return o, fmt.Errorf("update officer %s: %w", o.Name, errEmailTaken)
	}
	if err != nil {
		return o, fmt.Errorf("update officer %s: %w", o.Name, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return o, ErrNotFound
	}
	return Get(ctx, q, o.ID)
}

// SetActive activates or deactivates an officer's record. Deactivating
// him properly (OFF-3) is flow.DeactivateOfficer, which calls this. The
// database stamps when he was deactivated, which starts the REC-3 clock,
// and clears it when he is reactivated. Reactivating him once his
// contact details are deleted needs an email first (ErrNoEmail).
func SetActive(ctx context.Context, q Querier, id int64, active bool) error {
	if active {
		var noEmail bool
		err := q.QueryRowContext(ctx, `SELECT email IS NULL FROM officers WHERE id = ?`, id).Scan(&noEmail)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if noEmail {
			return ErrNoEmail
		}
	}
	res, err := q.ExecContext(ctx, `UPDATE officers SET active = ? WHERE id = ?`, active, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResumeEmail lets email go to an officer again after a bounce or a
// complaint stopped it (NOT-9). It returns false if it wasn't stopped.
func ResumeEmail(ctx context.Context, q Querier, id int64) (bool, error) {
	res, err := q.ExecContext(ctx, `UPDATE officers SET email_stopped = NULL, email_stopped_at = NULL
		WHERE id = ? AND email_stopped IS NOT NULL`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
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

const selectCols = `SELECT id, name, office, coalesce(team, ''), active, coalesce(email, ''), coalesce(mobile, ''),
	coalesce(contact_deleted_at, ''), coalesce(email_stopped, ''), coalesce(email_stopped_at, '') FROM officers`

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
	err := s.Scan(&o.ID, &o.Name, &office, &o.Team, &o.Active, &o.Email, &o.Mobile, &o.ContactDeleted,
		&o.EmailStopped, &o.EmailStoppedAt)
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

// Name is the office for reading: "Pastor (TE)", "Elder (RE)" or "Deacon".
func (o Office) Name() string {
	switch o {
	case TE:
		return "Pastor (TE)"
	case RE:
		return "Elder (RE)"
	case Deacon:
		return "Deacon"
	}
	return string(o)
}

// DisplayMobile shows a stored E.164 number for reading: "(407) 555-0101".
func DisplayMobile(m string) string {
	if len(m) == 12 && strings.HasPrefix(m, "+1") {
		return "(" + m[2:5] + ") " + m[5:8] + "-" + m[8:]
	}
	return m
}
