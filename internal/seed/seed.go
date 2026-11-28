// Package seed loads officers, staff, roles, the default day-of lead and
// base rosters from a JSON file into an empty database. Seed files in this repository use invented names and
// example.org addresses only (NFR-14).
package seed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/staff"
)

// File is the seed file format.
type File struct {
	Officers []Officer `json:"officers"`
	// Staff are people who aren't officers (viewers, a non-officer
	// administrator).
	Staff []Staff `json:"staff,omitempty"`
	// Roles maps a role ("admin", "viewer") to the names holding it (ACC-3).
	Roles map[string][]string `json:"roles,omitempty"`
	// DayOfLead names the default day-of lead, an officer (DAY-1).
	DayOfLead string `json:"day_of_lead,omitempty"`
	// Homes maps an RE's name to his home position code (OFF-5).
	Homes map[string]string `json:"homes"`
	// Rosters maps team → service number → position code → deacon name.
	Rosters map[string]map[string]map[string]string `json:"rosters"`
}

// Officer is one officer in a seed file. Active defaults to true.
type Officer struct {
	Name   string `json:"name"`
	Office string `json:"office"`
	Team   string `json:"team,omitempty"`
	Email  string `json:"email"`
	Mobile string `json:"mobile,omitempty"`
	Active *bool  `json:"active,omitempty"`
}

// Staff is one staff member in a seed file. Active defaults to true.
type Staff struct {
	Name   string `json:"name"`
	Email  string `json:"email"`
	Active *bool  `json:"active,omitempty"`
}

// ErrNotEmpty is returned when the database already has officers or staff.
var ErrNotEmpty = errors.New("seed: database already has officers or staff")

// Load reads a seed file and stores it in one transaction. Any error
// leaves the database unchanged.
func Load(ctx context.Context, d *sql.DB, r io.Reader) error {
	var f File
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("seed: %w", err)
	}

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM officers) + (SELECT count(*) FROM staff)`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrNotEmpty
	}

	// Names are unique across officers and staff, so roles can name either.
	ids := map[string]int64{}
	people := map[string]person.Ref{}
	for _, so := range f.Officers {
		if _, dup := people[so.Name]; dup {
			return fmt.Errorf("seed: %q listed twice", so.Name)
		}
		o := officer.Officer{
			Name: so.Name, Office: officer.Office(so.Office), Team: so.Team,
			Email: so.Email, Mobile: so.Mobile, Active: so.Active == nil || *so.Active,
		}
		o, err := officer.Create(ctx, tx, o)
		if err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		ids[o.Name] = o.ID
		people[o.Name] = person.OfficerRef(o.ID)
	}
	for _, ss := range f.Staff {
		if _, dup := people[ss.Name]; dup {
			return fmt.Errorf("seed: %q listed twice", ss.Name)
		}
		s, err := staff.Create(ctx, tx, staff.Staff{Name: ss.Name, Email: ss.Email, Active: ss.Active == nil || *ss.Active})
		if err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		people[s.Name] = person.StaffRef(s.ID)
	}
	for _, role := range sortedKeys(f.Roles) {
		for _, name := range f.Roles[role] {
			p, ok := people[name]
			if !ok {
				return fmt.Errorf("seed: role %s: unknown person %q", role, name)
			}
			if err := access.Grant(ctx, tx, p, access.Role(role), "system"); err != nil {
				return fmt.Errorf("seed: %s %s: %w", role, name, err)
			}
		}
	}
	lookup := func(name string) (int64, error) {
		id, ok := ids[name]
		if !ok {
			return 0, fmt.Errorf("seed: unknown officer %q", name)
		}
		return id, nil
	}

	if f.DayOfLead != "" {
		id, err := lookup(f.DayOfLead)
		if err != nil {
			return fmt.Errorf("%w (day-of lead)", err)
		}
		if err := dayof.SetDefault(ctx, tx, id); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}

	for _, name := range sortedKeys(f.Homes) {
		id, err := lookup(name)
		if err != nil {
			return err
		}
		if err := roster.SetHome(ctx, tx, id, f.Homes[name]); err != nil {
			return fmt.Errorf("seed: %s: %w", name, err)
		}
	}

	for _, team := range sortedKeys(f.Rosters) {
		for _, svc := range sortedKeys(f.Rosters[team]) {
			no, err := strconv.Atoi(svc)
			if err != nil {
				return fmt.Errorf("seed: team %s: bad service number %q", team, svc)
			}
			slots := f.Rosters[team][svc]
			for _, code := range sortedKeys(slots) {
				id, err := lookup(slots[code])
				if err != nil {
					return err
				}
				if err := roster.SetSlot(ctx, tx, team, no, code, id); err != nil {
					return fmt.Errorf("seed: %s: %w", slots[code], err)
				}
			}
		}
	}
	return tx.Commit()
}

// sortedKeys gives a deterministic load order, so errors are repeatable.
func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
