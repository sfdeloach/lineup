package roster

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/officer"
)

// Slot is one place on a team's base roster: a service list (1 or 2)
// and a morning position.
type Slot struct {
	ServiceNo int
	Code      string // L1 … W10
}

// Field is the slot's form field name, such as "s1-W7".
func (s Slot) Field() string { return fmt.Sprintf("s%d-%s", s.ServiceNo, s.Code) }

// ListName is e.g. "1st-service list".
func ListName(serviceNo int) string {
	if serviceNo == 1 {
		return "1st-service list"
	}
	return "2nd-service list"
}

func short(serviceNo int) string {
	if serviceNo == 1 {
		return "1st"
	}
	return "2nd"
}

// Team returns the deacons placed on a team's base roster, by slot,
// active or not.
func Team(ctx context.Context, q Querier, team string) (map[Slot]int64, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT s.service_no, p.code, s.officer_id FROM base_roster_slots s
		JOIN positions p ON p.id = s.position_id WHERE s.team = ?`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[Slot]int64{}
	for rows.Next() {
		var s Slot
		var id int64
		if err := rows.Scan(&s.ServiceNo, &s.Code, &id); err != nil {
			return nil, err
		}
		m[s] = id
	}
	return m, rows.Err()
}

// Homes returns each RE's home position code, by officer, active or not.
func Homes(ctx context.Context, q Querier) (map[int64]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT h.officer_id, p.code FROM re_home_positions h JOIN positions p ON p.id = h.position_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]string{}
	for rows.Next() {
		var id int64
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			return nil, err
		}
		m[id] = code
	}
	return m, rows.Err()
}

// homeHolders maps each home position code to its RE's name.
func homeHolders(ctx context.Context, q Querier) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT p.code, o.name FROM re_home_positions h
		JOIN positions p ON p.id = h.position_id JOIN officers o ON o.id = h.officer_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var code, name string
		if err := rows.Scan(&code, &name); err != nil {
			return nil, err
		}
		m[code] = name
	}
	return m, rows.Err()
}

func officers(ctx context.Context, q Querier) (map[int64]officer.Officer, error) {
	os, err := officer.List(ctx, q)
	if err != nil {
		return nil, err
	}
	m := make(map[int64]officer.Officer, len(os))
	for _, o := range os {
		m[o.ID] = o
	}
	return m, nil
}

func morningCodes(ctx context.Context, q Querier) (map[string]bool, error) {
	ps, err := Positions(ctx, q, "morning")
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, p := range ps {
		m[p.Code] = true
	}
	return m, nil
}

// CheckTeam says what's wrong with a team's base roster as the
// administrator wants it (OFF-5): want maps every deacon slot to an
// officer, or 0 for vacant. Each problem is keyed by the slot's field.
// A man already in a slot may stay there after he is deactivated (his
// place is skipped at generation, OFF-2), but nobody inactive can be
// newly placed.
func CheckTeam(ctx context.Context, q Querier, team string, want map[Slot]int64) (check.Problems, error) {
	p := check.Problems{}
	if team != "A" && team != "B" {
		return nil, fmt.Errorf("roster: no team %q", team)
	}
	have, err := Team(ctx, q, team)
	if err != nil {
		return nil, err
	}
	os, err := officers(ctx, q)
	if err != nil {
		return nil, err
	}
	homes, err := homeHolders(ctx, q)
	if err != nil {
		return nil, err
	}
	codes, err := morningCodes(ctx, q)
	if err != nil {
		return nil, err
	}
	seen := map[int]map[int64]Slot{1: {}, 2: {}}
	for _, s := range sortedSlots(want) {
		id := want[s]
		if s.ServiceNo != 1 && s.ServiceNo != 2 || !codes[s.Code] {
			return nil, fmt.Errorf("roster: no slot %s", s.Field())
		}
		if id == 0 {
			continue
		}
		if re, ok := homes[s.Code]; ok {
			p.Add(s.Field(), fmt.Sprintf("%s is %s's home position, so it can't hold a deacon.", s.Code, re))
			continue
		}
		o, ok := os[id]
		switch {
		case !ok:
			p.Add(s.Field(), "Choose a deacon from the list.")
			continue
		case o.Office != officer.Deacon:
			p.Add(s.Field(), fmt.Sprintf("%s isn't a deacon. REs serve at their home position, and pastors don't serve positions 1–10.", o.Name))
			continue
		case !o.Active && have[s] != id:
			p.Add(s.Field(), fmt.Sprintf("%s is inactive. Choose an active deacon or leave it vacant.", o.Name))
			continue
		}
		if at, dup := seen[s.ServiceNo][id]; dup {
			p.Add(s.Field(), fmt.Sprintf("%s is already at %s on the %s. A man can appear only once in a service.",
				o.Name, at.Code, ListName(s.ServiceNo)))
			continue
		}
		seen[s.ServiceNo][id] = s
	}
	return p, nil
}

func sortedSlots(m map[Slot]int64) []Slot {
	ss := make([]Slot, 0, len(m))
	for s := range m {
		ss = append(ss, s)
	}
	sort.Slice(ss, func(i, j int) bool {
		if ss[i].ServiceNo != ss[j].ServiceNo {
			return ss[i].ServiceNo < ss[j].ServiceNo
		}
		return sortKey(ss[i].Code) < sortKey(ss[j].Code)
	})
	return ss
}

// sortKey orders codes as the positions are shown: L1 … L10, W1 … W10.
func sortKey(code string) string {
	n := strings.TrimLeft(code, "LW")
	if len(n) == 1 {
		n = "0" + n
	}
	return code[:1] + n
}

// Change is one place changed, for the audit log, such as
// "1st W7: Deacon Baker → vacant".
type Change struct{ Place, Old, New string }

func nameOr(os map[int64]officer.Officer, id int64, none string) string {
	if id == 0 {
		return none
	}
	return os[id].Name
}

// SaveTeam writes a team's base roster after CheckTeam, changing only
// the slots that differ, and returns what changed.
func SaveTeam(ctx context.Context, tx *sql.Tx, team string, want map[Slot]int64) ([]Change, error) {
	p, err := CheckTeam(ctx, tx, team, want)
	if err != nil {
		return nil, err
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	have, err := Team(ctx, tx, team)
	if err != nil {
		return nil, err
	}
	os, err := officers(ctx, tx)
	if err != nil {
		return nil, err
	}
	var cs []Change
	// Clear first, so moving a man from one place to another on the
	// same list doesn't clash with himself.
	for _, s := range sortedSlots(want) {
		if want[s] != have[s] && have[s] != 0 {
			if err := ClearSlot(ctx, tx, team, s.ServiceNo, s.Code); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range sortedSlots(want) {
		if want[s] == have[s] {
			continue
		}
		if want[s] != 0 {
			if err := SetSlot(ctx, tx, team, s.ServiceNo, s.Code, want[s]); err != nil {
				return nil, err
			}
		}
		cs = append(cs, Change{Place: short(s.ServiceNo) + " " + s.Code,
			Old: nameOr(os, have[s], "vacant"), New: nameOr(os, want[s], "vacant")})
	}
	return cs, nil
}

// HomeField is the form field for an RE's home position, "home-7".
func HomeField(officerID int64) string { return fmt.Sprintf("home-%d", officerID) }

// CheckHomes says what's wrong with the REs' home positions as the
// administrator wants them (OFF-5): want maps an RE to a morning
// position code, or "" for none. A home position is the same in both
// base rosters and both services, so no deacon may hold it on any list.
func CheckHomes(ctx context.Context, q Querier, want map[int64]string) (check.Problems, error) {
	p := check.Problems{}
	have, err := Homes(ctx, q)
	if err != nil {
		return nil, err
	}
	os, err := officers(ctx, q)
	if err != nil {
		return nil, err
	}
	codes, err := morningCodes(ctx, q)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return os[ids[i]].Name < os[ids[j]].Name })
	taken := map[string]string{}
	for _, id := range ids {
		code, f := want[id], HomeField(id)
		o, ok := os[id]
		if !ok || o.Office != officer.RE {
			return nil, fmt.Errorf("roster: officer %d is not an RE", id)
		}
		if code == "" {
			continue
		}
		switch {
		case !codes[code]:
			p.Add(f, "Choose a morning position, L1 to W10.")
			continue
		case !o.Active && have[id] != code:
			p.Add(f, fmt.Sprintf("%s is inactive. Choose No home position.", o.Name))
			continue
		}
		if other, dup := taken[code]; dup {
			p.Add(f, fmt.Sprintf("%s is already %s's home position.", code, other))
			continue
		}
		taken[code] = o.Name
		var held []string
		rows, err := q.QueryContext(ctx, `
			SELECT o.name, s.team, s.service_no FROM base_roster_slots s
			JOIN positions p ON p.id = s.position_id JOIN officers o ON o.id = s.officer_id
			WHERE p.code = ? ORDER BY s.team, s.service_no`, code)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name, team string
			var no int
			if err := rows.Scan(&name, &team, &no); err != nil {
				rows.Close()
				return nil, err
			}
			held = append(held, fmt.Sprintf("%s (Team %s %s)", name, team, ListName(no)))
		}
		rows.Close()
		if len(held) > 0 {
			p.Add(f, fmt.Sprintf("%s is held by %s. Make it vacant on the base roster first.", code, strings.Join(held, " and ")))
		}
	}
	return p, nil
}

// HomeChange is one RE's home position changed.
type HomeChange struct {
	OfficerID int64
	Name      string
	Old, New  string // codes, "" for none
}

// SaveHomes writes the REs' home positions after CheckHomes, changing
// only those that differ, and returns what changed.
func SaveHomes(ctx context.Context, tx *sql.Tx, want map[int64]string) ([]HomeChange, error) {
	p, err := CheckHomes(ctx, tx, want)
	if err != nil {
		return nil, err
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	have, err := Homes(ctx, tx)
	if err != nil {
		return nil, err
	}
	os, err := officers(ctx, tx)
	if err != nil {
		return nil, err
	}
	var cs []HomeChange
	for id, code := range want {
		if have[id] != code {
			cs = append(cs, HomeChange{OfficerID: id, Name: os[id].Name, Old: have[id], New: code})
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	// Clear first, so two REs can swap positions.
	for _, c := range cs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM re_home_positions WHERE officer_id = ?`, c.OfficerID); err != nil {
			return nil, err
		}
	}
	for _, c := range cs {
		if c.New != "" {
			if err := SetHome(ctx, tx, c.OfficerID, c.New); err != nil {
				return nil, err
			}
		}
	}
	return cs, nil
}
