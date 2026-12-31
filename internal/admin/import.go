package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/sheet"
	"github.com/sfdeloach/lineup/internal/staff"
)

// ErrHasOfficers is returned when loading an officer list into a
// database that already has officers: the load happens once (OFF-10).
var ErrHasOfficers = errors.New("Lineup already has officers, and the list is loaded only once: make changes on the Officers screen")

// errUndo makes inTx roll back work that went well or found problems.
var errUndo = errors.New("undo")

// ImportOfficers loads the officer list read from a spreadsheet, in the
// file's order, all or nothing (OFF-10). Rows the database's other
// people rule out come back as problems, and then nothing is stored.
// With checkOnly, it does the same work and stores nothing either way.
// Neither problems nor errors name anyone or repeat a contact detail.
func ImportOfficers(ctx context.Context, d *sql.DB, a Actor, rows []sheet.Row, checkOnly bool, now time.Time) ([]sheet.Problem, error) {
	var ps []sheet.Problem
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM officers`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrHasOfficers
		}
		ss, err := staff.List(ctx, tx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			p := check.Problems{}
			for _, s := range ss {
				if strings.EqualFold(s.Name, r.Officer.Name) {
					p.Add("name", "A staff member has the same name.")
				}
				if s.Email != "" && strings.EqualFold(s.Email, r.Officer.Email) {
					p.Add("email", "A staff member uses this address.")
				}
			}
			if len(p) > 0 {
				ps = append(ps, sheet.Problems(r.Line, p)...)
				continue
			}
			o, err := officer.Create(ctx, tx, r.Officer)
			var ce *check.Error
			if errors.As(err, &ce) {
				ps = append(ps, sheet.Problems(r.Line, ce.Problems)...)
				continue
			}
			if err != nil {
				if in := errors.Unwrap(err); in != nil {
					err = in // without his name
				}
				return fmt.Errorf("line %d couldn't be stored: %w", r.Line, err)
			}
			detail := audit.Diff(officerFields(o)...)
			if !o.Active {
				detail += "; active: no"
			}
			if err := a.record(ctx, tx, audit.Officer, o.ID, o.Name, "import", detail, now); err != nil {
				return err
			}
		}
		if checkOnly || len(ps) > 0 {
			return errUndo
		}
		return nil
	})
	if errors.Is(err, errUndo) {
		err = nil
	}
	return ps, err
}

// AddAdmin adds a staff member and makes him an administrator, in one
// step: how a new database gets its first (ACC-3).
func AddAdmin(ctx context.Context, d *sql.DB, a Actor, s staff.Staff, now time.Time) (staff.Staff, error) {
	s.Active = true
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if s, err = staff.Create(ctx, tx, s); err != nil {
			return err
		}
		if err := a.record(ctx, tx, audit.Staff, s.ID, s.Name, "create",
			audit.Diff(audit.Field{Name: "name", New: s.Name}, audit.Field{Name: "email", New: s.Email, Contact: true}), now); err != nil {
			return err
		}
		p := person.StaffRef(s.ID)
		if err := access.Grant(ctx, tx, p, access.Admin, a.By); err != nil {
			return err
		}
		return a.record(ctx, tx, audit.Role, p.ID, s.Name, "grant "+string(access.Admin), p.String(), now)
	})
	return s, err
}
