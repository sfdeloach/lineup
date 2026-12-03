package web

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
)

// Base rosters (OFF-5): one page per team with both service lists, and
// one page for the REs' home positions, which appear in all four lists.
// A roster change reaches lineups generated afterwards; drafts already
// made are rebuilt only when the administrator asks (GEN-1).

type rosterCell struct {
	Field Field  // the deacon select; unused for a home position
	Home  string // the RE whose home position this is, if any
	Note  string // e.g. "Deacon Nash is inactive: generates open"
}

type rosterRow struct {
	Position roster.Position
	Cells    [2]rosterCell // 1st and 2nd service
}

type rosterData struct {
	Page
	Team   string
	Tabs   []navItem
	Rows   []rosterRow
	Drafts []lineup.Service
}

func rosterTabs(current string) []navItem {
	return []navItem{
		{"/admin/rosters/A", "Team A (odd months)", current == "A"},
		{"/admin/rosters/B", "Team B (even months)", current == "B"},
		{"/admin/rosters/homes", "RE home positions", current == "homes"},
	}
}

func rosterPath(team string) string { return "/admin/rosters/" + team }

// rosterForm lists every slot a deacon can be put in: each morning
// position on both lists, except RE home positions.
func (s *Server) rosterForm(r *http.Request, team string) (*Form, []roster.Slot, error) {
	ps, err := roster.Positions(r.Context(), s.DB, "morning")
	if err != nil {
		return nil, nil, err
	}
	homes, err := roster.Homes(r.Context(), s.DB)
	if err != nil {
		return nil, nil, err
	}
	isHome := map[string]bool{}
	for _, c := range homes {
		isHome[c] = true
	}
	var slots []roster.Slot
	var order []string
	for _, no := range []int{1, 2} {
		for _, p := range ps {
			if !isHome[p.Code] {
				sl := roster.Slot{ServiceNo: no, Code: p.Code}
				slots = append(slots, sl)
				order = append(order, sl.Field())
			}
		}
	}
	return newForm(order...), slots, nil
}

func (s *Server) rosterPage(w http.ResponseWriter, r *http.Request, status int, team string, f *Form) {
	ctx := r.Context()
	if team != "A" && team != "B" {
		s.notFound(w, r, "base roster")
		return
	}
	d := &rosterData{Page: s.page(r, "Team "+team+" base roster", "rosters"), Team: team, Tabs: rosterTabs(team)}
	have, err := roster.Team(ctx, s.DB, team)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if f == nil {
		f, _, err = s.rosterForm(r, team)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for sl, id := range have {
			f.Values[sl.Field()] = strconv.FormatInt(id, 10)
		}
	} else {
		d.Form = f
	}
	os, err := officer.List(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	byID := map[int64]officer.Officer{}
	var mine, others []Option
	for _, o := range os {
		byID[o.ID] = o
		if o.Office != officer.Deacon || !o.Active {
			continue
		}
		id := strconv.FormatInt(o.ID, 10)
		if o.Team == team {
			mine = append(mine, Option{id, o.Name})
		} else {
			others = append(others, Option{id, o.Name + " (Team " + o.Team + ")"})
		}
	}
	choices := append(append([]Option{{"", "Vacant (generates open)"}}, mine...), others...)

	entries := map[int][]roster.Entry{}
	for _, no := range []int{1, 2} {
		if entries[no], err = roster.List(ctx, s.DB, team, no); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	homeOf, err := homeNames(r, s)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, e := range entries[1] {
		row := rosterRow{Position: e.Position}
		for c, no := range []int{1, 2} {
			p := e.Position
			if name, ok := homeOf[p.Code]; ok {
				row.Cells[c] = rosterCell{Home: name}
				continue
			}
			sl := roster.Slot{ServiceNo: no, Code: p.Code}
			opts := choices
			if id := have[sl]; id != 0 && !byID[id].Active {
				o := byID[id]
				opts = append([]Option{{strconv.FormatInt(id, 10), o.Name + " (inactive, generates open)"}}, choices...)
				row.Cells[c].Note = o.Name + " is inactive, so this place generates open. Choose someone or leave it vacant."
			}
			fd := Field{Name: sl.Field(), Label: fmt.Sprintf("%s %d, %s", p.SideName(), p.Number, short(no)),
				Value: f.Values[sl.Field()], Error: f.Problems[sl.Field()], Options: opts}
			row.Cells[c].Field = fd
		}
		d.Rows = append(d.Rows, row)
	}
	if d.Drafts, err = admin.Drafts(ctx, s.DB, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, status, "rosters", d)
}

func short(no int) string {
	if no == 1 {
		return "1st service"
	}
	return "2nd service"
}

// homeNames maps each home position code to its RE's name.
func homeNames(r *http.Request, s *Server) (map[string]string, error) {
	homes, err := roster.Homes(r.Context(), s.DB)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for id, code := range homes {
		o, err := officer.Get(r.Context(), s.DB, id)
		if err != nil {
			return nil, err
		}
		m[code] = o.Name
	}
	return m, nil
}

func (s *Server) rosterShow(w http.ResponseWriter, r *http.Request) {
	s.rosterPage(w, r, http.StatusOK, r.PathValue("team"), nil)
}

func (s *Server) rosterSave(w http.ResponseWriter, r *http.Request) {
	team := r.PathValue("team")
	if team != "A" && team != "B" {
		s.notFound(w, r, "base roster")
		return
	}
	f, slots, err := s.rosterForm(r, team)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	pf, err := parseForm(w, r, f.Order...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	want := map[roster.Slot]int64{}
	for _, sl := range slots {
		v := pf.Get(sl.Field())
		if v == "" {
			want[sl] = 0
			continue
		}
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			pf.Problems.Add(sl.Field(), "Choose a deacon from the list, or Vacant.")
			continue
		}
		want[sl] = id
	}
	if len(pf.Problems) == 0 {
		_, err = admin.SaveTeamRoster(r.Context(), s.DB, actor(r), team, want, s.now())
		if err == nil {
			redirect(w, r, rosterPath(team), "roster-saved")
			return
		}
		if !pf.Refuse(err) {
			s.serverError(w, r, err)
			return
		}
	}
	s.rosterPage(w, r, http.StatusUnprocessableEntity, team, pf)
}

type homeRow struct {
	Officer officer.Officer
	Field   Field
}

type homesData struct {
	Page
	Tabs   []navItem
	Rows   []homeRow
	Drafts []lineup.Service
}

// homeREs is every active RE, and any inactive one who still has a home
// position (so it can be cleared), by name.
func (s *Server) homeREs(r *http.Request) ([]officer.Officer, map[int64]string, error) {
	os, err := officer.List(r.Context(), s.DB)
	if err != nil {
		return nil, nil, err
	}
	homes, err := roster.Homes(r.Context(), s.DB)
	if err != nil {
		return nil, nil, err
	}
	var res []officer.Officer
	for _, o := range os {
		if o.Office == officer.RE && (o.Active || homes[o.ID] != "") {
			res = append(res, o)
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Name < res[j].Name })
	return res, homes, nil
}

func (s *Server) homesPage(w http.ResponseWriter, r *http.Request, status int, f *Form) {
	ctx := r.Context()
	res, homes, err := s.homeREs(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &homesData{Page: s.page(r, "RE home positions", "rosters"), Tabs: rosterTabs("homes")}
	if f == nil {
		f = newForm()
		for _, o := range res {
			f.Values[roster.HomeField(o.ID)] = homes[o.ID]
		}
	} else {
		d.Form = f
	}
	ps, err := roster.Positions(ctx, s.DB, "morning")
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	opts := []Option{{"", "No home position"}}
	for _, p := range ps {
		opts = append(opts, Option{p.Code, fmt.Sprintf("%s: %s %d", p.Code, p.SideName(), p.Number)})
	}
	for _, o := range res {
		name := roster.HomeField(o.ID)
		label := o.Name
		if !o.Active {
			label += " (inactive)"
		}
		d.Rows = append(d.Rows, homeRow{Officer: o, Field: Field{Name: name, Label: label,
			Value: f.Values[name], Error: f.Problems[name], Options: opts}})
	}
	if d.Drafts, err = admin.Drafts(ctx, s.DB, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, status, "homes", d)
}

func (s *Server) homesShow(w http.ResponseWriter, r *http.Request) {
	s.homesPage(w, r, http.StatusOK, nil)
}

func (s *Server) homesSave(w http.ResponseWriter, r *http.Request) {
	res, _, err := s.homeREs(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	order := make([]string, len(res))
	for i, o := range res {
		order[i] = roster.HomeField(o.ID)
	}
	f, err := parseForm(w, r, order...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	want := map[int64]string{}
	for _, o := range res {
		want[o.ID] = f.Get(roster.HomeField(o.ID))
	}
	_, err = admin.SaveHomes(r.Context(), s.DB, actor(r), want, s.now())
	if err == nil {
		redirect(w, r, "/admin/rosters/homes", "homes-saved")
		return
	}
	if !f.Refuse(err) {
		s.serverError(w, r, err)
		return
	}
	s.homesPage(w, r, http.StatusUnprocessableEntity, f)
}

// rebuildDrafts builds every draft lineup again from the base rosters
// (GEN-1). Nobody has been told of a draft, so it is one button.
func (s *Server) rebuildDrafts(w http.ResponseWriter, r *http.Request) {
	back := r.PostFormValue("back")
	if back != "/admin/rosters/A" && back != "/admin/rosters/B" && back != "/admin/rosters/homes" {
		back = "/admin/rosters/A"
	}
	if _, err := admin.RebuildDrafts(r.Context(), s.DB, actor(r), s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, back, "drafts-rebuilt")
}
