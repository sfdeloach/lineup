package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Evening services (EVE-1 to EVE-5, EVE-10, GEN-5): the administrator
// enters each one's preacher and TEs present, and keeps the rotation
// order the REs are picked from.

// eveningRow is one upcoming evening service on the Evening page.
type eveningRow struct {
	Key      string
	When     string // e.g. "Sun Jan 17, 2027 at 6:00 pm"
	Preacher string // "" if not entered
	TEs      string // the TEs present, or "none"
	Spots    string // e.g. "2 pastors, 4 elders"
	State    string // Not entered, Held, Entered, Draft, Published
	Note     string // what happens next
	Entered  bool
}

type eveningListData struct {
	Page
	Rows []eveningRow
}

// eveningState works out an occasion's row on the Evening page.
func (s *Server) eveningState(ctx context.Context, o calendar.Occasion, set settings.Settings) (eveningRow, error) {
	r := eveningRow{Key: o.Key, When: longDate(o.Date) + " at " + times(o.Times)}
	e, err := evening.Get(ctx, s.DB, o.Key)
	switch {
	case err == nil:
		r.Entered, r.Preacher, r.TEs = true, e.Preacher(), evening.Names(e.TEs)
		placed, _ := e.Serving()
		_, res := evening.Spots(len(placed))
		r.Spots = fmt.Sprintf("%d %s, %d %s", len(placed), plural(len(placed), "pastor", "pastors"),
			len(res), plural(len(res), "elder", "elders"))
	case !errors.Is(err, evening.ErrNotEntered):
		return r, err
	}
	ss, err := lineup.ForOccasion(ctx, s.DB, o.Key)
	if err != nil {
		return r, err
	}
	due, err := set.Due(o.Date)
	if err != nil {
		return r, err
	}
	published := len(ss) > 0 && ss[0].Status == lineup.Published
	switch {
	case published:
		r.State, r.Note = "Published", "Published. Changes after publishing come with a later version."
	case !r.Entered && len(ss) > 0 && !s.now().Before(due.Publish):
		r.State, r.Note = "Held", "Held back. Enter the preacher and pastors and it is published at once."
	case !r.Entered:
		r.State = "Not entered"
		r.Note = fmt.Sprintf("Administrators are reminded %s. Held back if not entered by %s.",
			due.Publish.AddDate(0, 0, -2).Format("Mon Jan 2"), due.Publish.Format("Mon Jan 2, 3:04 pm"))
	case len(ss) > 0:
		r.State, r.Note = "Draft", "Elders picked. Published "+due.Publish.Format("Mon Jan 2, 3:04 pm")+"."
	default:
		r.State, r.Note = "Entered", "The lineup is drawn up "+fmt.Sprint(set.GenerateDays)+" days before."
	}
	return r, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (s *Server) eveningList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	set, err := settings.Load(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	local := s.now().In(lineup.Zone)
	os, err := calendar.Effective(ctx, s.DB, set.Calendar, local.Format(lineup.DateLayout),
		local.AddDate(1, 0, 0).Format(lineup.DateLayout))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := eveningListData{Page: s.page(r, "Evening services", "evening")}
	for _, o := range os {
		if o.Format != calendar.Evening || o.Source == calendar.Cancelled {
			continue
		}
		row, err := s.eveningState(ctx, o, set)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Rows = append(d.Rows, row)
	}
	s.renderAdmin(w, http.StatusOK, "evening-list", &d)
}

// eveningData is the page for one evening service's preacher and TEs.
type eveningData struct {
	Page
	Occasion  calendar.Occasion
	When      string
	Row       eveningRow
	Preachers []Option   // each active TE, then a guest
	TEs       CheckGroup // the TEs present
	Locked    bool       // published: can't be changed yet
	Lineup    []lineup.Assignment
}

// activeTEs lists the active TEs by name.
func (s *Server) activeTEs(ctx context.Context) ([]officer.Officer, error) {
	all, err := officer.List(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	var out []officer.Officer
	for _, o := range all {
		if o.Active && o.Office == officer.TE {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func teField(id int64) string { return "te-" + strconv.FormatInt(id, 10) }

// guestValue is the preacher choice for a guest preacher.
const guestValue = "guest"

// findEvening loads the evening occasion named in the path, or answers
// 404.
func (s *Server) findEvening(w http.ResponseWriter, r *http.Request) (calendar.Occasion, settings.Settings, bool) {
	set, err := settings.Load(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return calendar.Occasion{}, set, false
	}
	o, err := calendar.Find(r.Context(), s.DB, set.Calendar, r.PathValue("key"))
	if errors.Is(err, calendar.ErrNotFound) || (err == nil && (o.Format != calendar.Evening || o.Source == calendar.Cancelled)) {
		s.notFound(w, "evening service")
		return o, set, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return o, set, false
	}
	return o, set, true
}

func (s *Server) eveningShow(w http.ResponseWriter, r *http.Request) {
	o, set, ok := s.findEvening(w, r)
	if !ok {
		return
	}
	tes, err := s.activeTEs(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := newForm(eveningFields(tes)...)
	e, err := evening.Get(r.Context(), s.DB, o.Key)
	switch {
	case err == nil:
		f.Values["preacher"] = strconv.FormatInt(e.PreacherID, 10)
		if e.Guest {
			f.Values["preacher"] = guestValue
		}
		for _, t := range e.TEs {
			f.Values[teField(t.ID)] = "1"
		}
	case !errors.Is(err, evening.ErrNotEntered):
		s.serverError(w, r, err)
		return
	}
	s.eveningPage(w, r, http.StatusOK, o, set, tes, f, "")
}

func eveningFields(tes []officer.Officer) []string {
	fs := []string{"preacher", "tes"}
	for _, t := range tes {
		fs = append(fs, teField(t.ID))
	}
	return fs
}

func (s *Server) eveningPage(w http.ResponseWriter, r *http.Request, status int, o calendar.Occasion, set settings.Settings,
	tes []officer.Officer, f *Form, problem string) {
	ctx := r.Context()
	row, err := s.eveningState(ctx, o, set)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := eveningData{Page: s.page(r, "Evening service, "+longDate(o.Date), "evening"), Occasion: o, When: row.When, Row: row,
		Locked: row.State == "Published"}
	d.Form, d.Problem = f, problem
	for _, t := range tes {
		d.Preachers = append(d.Preachers, Option{strconv.FormatInt(t.ID, 10), t.Name})
		d.TEs.Boxes = append(d.TEs.Boxes, Box{teField(t.ID), t.Name, f.Get(teField(t.ID)) == "1"})
	}
	d.Preachers = append(d.Preachers, Option{guestValue, "A guest preacher"})
	d.TEs.Field = Field{Name: "tes", Label: "Pastors present",
		Hint:  "Tick every pastor who will be there, the preacher too. The preacher stays in the pulpit; the others serve Lakeside, transept first.",
		Error: f.Problems["tes"]}
	ss, err := lineup.ForOccasion(ctx, s.DB, o.Key)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if len(ss) > 0 {
		if d.Lineup, err = lineup.Assignments(ctx, s.DB, ss[0].ID); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	s.renderAdmin(w, status, "evening", &d)
}

func (s *Server) eveningSave(w http.ResponseWriter, r *http.Request) {
	o, set, ok := s.findEvening(w, r)
	if !ok {
		return
	}
	tes, err := s.activeTEs(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f, err := parseForm(w, r, eveningFields(tes)...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	e := evening.Entry{Occasion: o.Key}
	switch p := f.Get("preacher"); p {
	case guestValue:
		e.Guest = true
	case "":
	default:
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			f.Problems.Add("preacher", "Choose who preaches, or a guest preacher.")
		}
		e.PreacherID = id
	}
	for _, t := range tes {
		if f.Get(teField(t.ID)) == "1" {
			e.TEs = append(e.TEs, evening.TE{ID: t.ID, Name: t.Name})
		}
	}
	if len(f.Problems) > 0 {
		s.eveningPage(w, r, http.StatusUnprocessableEntity, o, set, tes, f, "")
		return
	}
	res, err := admin.SaveEvening(r.Context(), s.DB, actor(r), e, s.now())
	switch {
	case f.Refuse(err):
		s.eveningPage(w, r, http.StatusUnprocessableEntity, o, set, tes, f, "")
	case errors.Is(err, flow.ErrEveningPublished):
		s.eveningPage(w, r, http.StatusConflict, o, set, tes, f,
			"This lineup is already published, so its preacher and pastors can't be changed here yet.")
	case err != nil:
		s.serverError(w, r, err)
	case res.Published:
		redirect(w, r, "/admin/evening", "evening-published")
	default:
		redirect(w, r, "/admin/evening", "evening-saved")
	}
}

// rotationRow is one RE in the rotation order.
type rotationRow struct {
	Member rotation.Member
	Place  Field  // the place entered
	Next   string // his next evening: picked, unavailable, or ""
}

type rotationData struct {
	Page
	Rows []rotationRow
	Next string // the next evening service, e.g. "Sun Jan 17, 2027"; "" if none
}

// nextEvening is the next evening service that hasn't started, if any.
func (s *Server) nextEvening(ctx context.Context) (lineup.Service, bool, error) {
	ss, err := lineup.UpcomingServices(ctx, s.DB, s.today())
	if err != nil {
		return lineup.Service{}, false, err
	}
	for _, sv := range ss {
		starts, err := sv.StartsAt()
		if sv.Format == "evening" && sv.Status != lineup.Cancelled && err == nil && s.now().Before(starts) {
			return sv, true, nil
		}
	}
	return lineup.Service{}, false, nil
}

func (s *Server) rotationShow(w http.ResponseWriter, r *http.Request) {
	ms, err := rotation.Order(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := newForm(rotationFields(ms)...)
	for _, m := range ms {
		f.Values[rotation.Field(m.OfficerID)] = strconv.Itoa(m.Place)
	}
	s.rotationPage(w, r, http.StatusOK, ms, f)
}

func rotationFields(ms []rotation.Member) []string {
	fs := make([]string, len(ms))
	for i, m := range ms {
		fs[i] = rotation.Field(m.OfficerID)
	}
	return fs
}

func (s *Server) rotationPage(w http.ResponseWriter, r *http.Request, status int, ms []rotation.Member, f *Form) {
	ctx := r.Context()
	d := rotationData{Page: s.page(r, "Evening rotation order", "evening")}
	d.Form = f
	next, ok, err := s.nextEvening(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	held, away := map[int64]string{}, map[int64]bool{}
	if ok {
		d.Next = longDate(next.Date)
		as, err := lineup.Assignments(ctx, s.DB, next.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, a := range as {
			if a.OfficerID != 0 && (a.State == lineup.Assigned || a.State == lineup.Confirmed) {
				held[a.OfficerID] = a.Position.Name()
			}
		}
		if away, err = unavail.Who(ctx, s.DB, next.Date, unavail.Evening); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	for _, m := range ms {
		name := rotation.Field(m.OfficerID)
		row := rotationRow{Member: m, Place: Field{Name: name, Label: "Place for " + m.Name, Type: "number",
			Value: f.Get(name), Error: f.Problems[name]}}
		switch {
		case held[m.OfficerID] != "":
			row.Next = "Serving, " + held[m.OfficerID]
		case away[m.OfficerID]:
			row.Next = "Unavailable"
		}
		d.Rows = append(d.Rows, row)
	}
	s.renderAdmin(w, status, "rotation", &d)
}

func (s *Server) rotationSave(w http.ResponseWriter, r *http.Request) {
	ms, err := rotation.Order(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f, err := parseForm(w, r, rotationFields(ms)...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	places := map[int64]string{}
	for _, m := range ms {
		places[m.OfficerID] = f.Get(rotation.Field(m.OfficerID))
	}
	_, err = admin.SaveRotation(r.Context(), s.DB, actor(r), places, s.now())
	switch {
	case f.Refuse(err):
		s.rotationPage(w, r, http.StatusUnprocessableEntity, ms, f)
	case err != nil:
		s.serverError(w, r, err)
	default:
		redirect(w, r, "/admin/evening/order", "rotation-saved")
	}
}
