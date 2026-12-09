// Package person names anyone Lineup acts for or writes to: an officer
// or a staff member. A Ref ("officer:3", "staff:1") is how actors and
// message recipients are recorded, so notices, roles and the audit trail
// work the same for both (SPEC §4, NOT-13).
package person

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/staff"
)

// Kinds of person.
const (
	Officer = "officer"
	Staff   = "staff"
)

// Ref identifies one person.
type Ref struct {
	Kind string
	ID   int64
}

// OfficerRef and StaffRef build Refs.
func OfficerRef(id int64) Ref { return Ref{Officer, id} }
func StaffRef(id int64) Ref   { return Ref{Staff, id} }

// String is "officer:N" or "staff:N", the form used for actors (CRC-1).
func (r Ref) String() string { return fmt.Sprintf("%s:%d", r.Kind, r.ID) }

// IsZero reports whether r names nobody.
func (r Ref) IsZero() bool { return r == Ref{} }

// Valid reports whether r names a kind of person with a positive ID.
func (r Ref) Valid() bool { return (r.Kind == Officer || r.Kind == Staff) && r.ID > 0 }

// ErrBadRef is returned by ParseRef for anything but "officer:N" or "staff:N".
var ErrBadRef = errors.New("person: want officer:N or staff:N")

// ParseRef reads the String form of a Ref.
func ParseRef(s string) (Ref, error) {
	kind, id, ok := strings.Cut(s, ":")
	n, err := strconv.ParseInt(id, 10, 64)
	r := Ref{kind, n}
	if !ok || err != nil || !r.Valid() || r.String() != s {
		return Ref{}, ErrBadRef
	}
	return r, nil
}

// Person is what Lineup needs to address someone. Mobile is set only
// for officers who gave one.
type Person struct {
	Ref    Ref
	Name   string
	Email  string
	Mobile string
	Active bool
	// EmailStopped is "bounce" or "complaint" when SES reports stopped
	// email to him (NOT-9); empty otherwise.
	EmailStopped string
}

// FromOfficer is the Person for an officer record already loaded.
func FromOfficer(o officer.Officer) Person {
	return Person{Ref: OfficerRef(o.ID), Name: o.Name, Email: o.Email, Mobile: o.Mobile, Active: o.Active,
		EmailStopped: o.EmailStopped}
}

// ErrNotFound is returned when no person matches a Ref.
var ErrNotFound = errors.New("person not found")

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier = officer.Querier

// Lookup returns the person a Ref names.
func Lookup(ctx context.Context, q Querier, r Ref) (Person, error) {
	switch r.Kind {
	case Officer:
		o, err := officer.Get(ctx, q, r.ID)
		if errors.Is(err, officer.ErrNotFound) {
			return Person{}, fmt.Errorf("%w: %s", ErrNotFound, r)
		}
		if err != nil {
			return Person{}, err
		}
		return FromOfficer(o), nil
	case Staff:
		s, err := staff.Get(ctx, q, r.ID)
		if errors.Is(err, staff.ErrNotFound) {
			return Person{}, fmt.Errorf("%w: %s", ErrNotFound, r)
		}
		if err != nil {
			return Person{}, err
		}
		return Person{Ref: r, Name: s.Name, Email: s.Email, Active: s.Active, EmailStopped: s.EmailStopped}, nil
	}
	return Person{}, fmt.Errorf("%w: %q", ErrBadRef, r.String())
}

// ByEmail returns the officer or staff member with this email address,
// matched without regard to case. An address belongs to one person
// across both (migration 0006). It returns ErrNotFound for anyone else.
func ByEmail(ctx context.Context, q Querier, email string) (Person, error) {
	email = strings.TrimSpace(email)
	var kind string
	var id int64
	err := q.QueryRowContext(ctx, `
		SELECT 'officer', id FROM officers WHERE email = ? COLLATE NOCASE
		UNION ALL
		SELECT 'staff', id FROM staff WHERE email = ? COLLATE NOCASE
		LIMIT 1`, email, email).Scan(&kind, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, ErrNotFound
	}
	if err != nil {
		return Person{}, err
	}
	return Lookup(ctx, q, Ref{kind, id})
}
