package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/settings"
)

// The calendar (CAL-1 to CAL-5, CAL-9): twelve months of occasions,
// marked as by the rule, changed, added or cancelled, with each one's
// lineup state; a form to change, cancel, add or remove one; and each
// year's Ligonier Sunday. A change that would cancel a published lineup
// shows a confirmation page first (CAL-5).

type calendarRow struct {
	Occasion calendar.Occasion
	When     string // "Sun Jan 3, 2027"
	Times    string // "9:30 am and 11:00 am"
	Source   string // in words
	Lineup   string // in words
}

type ligonierRow struct {
	Year int
	Date string // "" when not entered
	Note string
}

type calendarData struct {
	Page
	Range       string
	Prev, Next  string
	Rows        []calendarRow
	Ligonier    []ligonierRow
	GenerateDay int
}

func clock(hhmm string) string {
	t, err := time.Parse(lineup.TimeLayout, hhmm)
	if err != nil {
		return hhmm
	}
	return t.Format("3:04 pm")
}

func times(ts []string) string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = clock(t)
	}
	return strings.Join(out, " and ")
}

func longDate(day string) string {
	t, err := lineup.ParseDate(day)
	if err != nil {
		return day
	}
	return t.Format("Mon Jan 2, 2006")
}

func sourceText(o calendar.Occasion) string {
	switch o.Source {
	case calendar.ByRule:
		return "By the rule"
	case calendar.Added:
		return "Added by hand"
	case calendar.Cancelled:
		return "Cancelled by hand"
	}
	if o.RuleDate != o.Date {
		return "Changed by hand (the rule date is " + longDate(o.RuleDate) + ")"
	}
	return "Changed by hand"
}

func (s *Server) calendarView(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now().In(lineup.Zone)
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if v := r.URL.Query().Get("from"); v != "" {
		t, err := time.Parse("2006-01", v)
		if err != nil || t.Year() < 2000 || t.Year() > 2199 {
			s.notFound(w, "month")
			return
		}
		start = t
	}
	end := start.AddDate(1, 0, -1)
	set, err := settings.Load(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	os, err := calendar.Effective(ctx, s.DB, set.Calendar, start.Format(lineup.DateLayout), end.Format(lineup.DateLayout))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &calendarData{Page: s.page(r, "Calendar", "calendar"),
		Range: start.Format("January 2006") + " to " + end.Format("January 2006"),
		Prev:  start.AddDate(-1, 0, 0).Format("2006-01"), Next: start.AddDate(1, 0, 0).Format("2006-01"),
		GenerateDay: set.GenerateDays}
	for _, o := range os {
		row := calendarRow{Occasion: o, When: longDate(o.Date), Times: times(o.Times), Source: sourceText(o)}
		switch {
		case o.Source == calendar.Cancelled:
			row.Lineup = "None: cancelled"
		case o.Format == calendar.Evening:
			row.Lineup = "Evening lineups aren't built yet"
		default:
			ss, err := lineup.ForOccasion(ctx, s.DB, o.Key)
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			row.Lineup = lineupState(ss, o, set.GenerateDays)
		}
		d.Rows = append(d.Rows, row)
	}
	for y := start.Year(); y <= end.Year(); y++ {
		lig, err := calendar.Ligonier(ctx, s.DB, y)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		lr := ligonierRow{Year: y, Date: lig}
		if lig != "" {
			lr.Note = longDate(lig)
			for _, o := range calendar.Rule(y, lig, set.Calendar) {
				if o.Kind == calendar.KindMorning && o.Date != lig && o.Date[:7] == lig[:7] {
					if t, _ := lineup.ParseDate(o.Date); t.Day() > 7 {
						lr.Note += ", the 1st Sunday: that month's morning service moves to " + longDate(o.Date)
					}
				}
			}
		}
		d.Ligonier = append(d.Ligonier, lr)
	}
	s.renderAdmin(w, http.StatusOK, "calendar", d)
}

func lineupState(ss []lineup.Service, o calendar.Occasion, days int) string {
	if len(ss) == 0 {
		t, err := lineup.ParseDate(o.Date)
		if err != nil {
			return "Not generated yet"
		}
		return "Not generated yet (generated " + t.AddDate(0, 0, -days).Format("Mon Jan 2") + ")"
	}
	s := ss[0]
	switch {
	case s.Frozen():
		return "Published and frozen"
	case s.Status == lineup.Published:
		return "Published"
	}
	return "Draft"
}

// occasion form

type occasionData struct {
	Page
	Occasion calendar.Occasion
	Adding   bool
	Action   string // the form's action URL
	Rule     string // the rule's date and times, in words
	Source   string
}

var occasionFields = []string{"action", "date", "format", "time1", "time2"}

func occasionForm(o calendar.Occasion) *Form {
	f := newForm(occasionFields...)
	f.Values["action"] = "change"
	f.Values["date"], f.Values["format"] = o.Date, o.Format
	if o.Source == calendar.Cancelled {
		f.Values["action"] = "cancel"
	}
	if len(o.Times) > 0 {
		f.Values["time1"] = o.Times[0]
	}
	if len(o.Times) > 1 {
		f.Values["time2"] = o.Times[1]
	}
	return f
}

func (f *Form) change() calendar.Change {
	if f.Get("action") == "cancel" {
		return calendar.Change{Cancelled: true}
	}
	c := calendar.Change{Date: f.Get("date"), Format: f.Get("format"), Times: []string{f.Get("time1")}}
	if t := f.Get("time2"); t != "" {
		c.Times = append(c.Times, t)
	}
	return c
}

func (s *Server) findOccasion(w http.ResponseWriter, r *http.Request) (calendar.Occasion, settings.Settings, bool) {
	set, err := settings.Load(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return calendar.Occasion{}, set, false
	}
	o, err := calendar.Find(r.Context(), s.DB, set.Calendar, r.PathValue("key"))
	if errors.Is(err, calendar.ErrNotFound) {
		s.notFound(w, "calendar date")
		return o, set, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return o, set, false
	}
	return o, set, true
}

func (s *Server) occasionPage(w http.ResponseWriter, r *http.Request, status int, o calendar.Occasion, set settings.Settings, f *Form, problem string) {
	title := o.Name() + ", " + longDate(o.Date)
	d := &occasionData{Page: s.page(r, title, "calendar"), Occasion: o, Action: "/admin/calendar/" + o.Key,
		Source: sourceText(o)}
	if o.Kind != calendar.KindAdded {
		d.Rule = longDate(o.RuleDate) + " at " + times(set.Calendar.RuleTimes(o.Kind))
	}
	if f == nil {
		f = occasionForm(o)
	}
	// The template reads the values from the form; the error summary
	// shows only when it holds problems.
	d.Page.Form, d.Problem = f, problem
	s.renderAdmin(w, status, "occasion", d)
}

func (s *Server) occasionShow(w http.ResponseWriter, r *http.Request) {
	o, set, ok := s.findOccasion(w, r)
	if ok {
		s.occasionPage(w, r, http.StatusOK, o, set, nil, "")
	}
}

func (s *Server) occasionNew(w http.ResponseWriter, r *http.Request) {
	f := newForm(occasionFields...)
	f.Values["action"], f.Values["format"] = "change", calendar.Morning
	d := &occasionData{Page: s.page(r, "Add a service", "calendar"), Adding: true, Action: "/admin/calendar"}
	d.Page.Form = f
	s.renderAdmin(w, http.StatusOK, "occasion", d)
}

// calendarRefusal answers a calendar change that wasn't made: field
// problems (422), a confirmation still needed (200), or a started
// service (409). It reports whether it answered.
func (s *Server) calendarRefusal(w http.ResponseWriter, r *http.Request, err error, f *Form, retry func(problem string)) bool {
	var nc *admin.NeedsConfirm
	switch {
	case errors.As(err, &nc):
		s.confirmPage(w, r, nc.Impact, f, r.URL.Path)
		return true
	case errors.Is(err, admin.ErrStarted):
		retry("That service has already started, so it can't be changed.")
		return true
	case f != nil && f.Refuse(err):
		retry("")
		return true
	}
	return false
}

func (s *Server) occasionSave(w http.ResponseWriter, r *http.Request) {
	o, set, ok := s.findOccasion(w, r)
	if !ok {
		return
	}
	f, err := parseForm(w, r, occasionFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if o.Kind == calendar.KindAdded && f.Get("action") == "cancel" {
		f.Values["action"] = "change"
	}
	err = admin.ChangeOccasion(r.Context(), s.DB, actor(r), o.Key, f.change(), r.PostFormValue("confirm") == "1", s.now())
	if err == nil {
		redirect(w, r, "/admin/calendar", "occasion-saved")
		return
	}
	if !s.calendarRefusal(w, r, err, f, func(problem string) {
		code := http.StatusUnprocessableEntity
		if problem != "" {
			code = http.StatusConflict
		}
		s.occasionPage(w, r, code, o, set, f, problem)
	}) {
		s.serverError(w, r, err)
	}
}

func (s *Server) occasionAdd(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, occasionFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	f.Values["action"] = "change"
	_, err = admin.AddService(r.Context(), s.DB, actor(r), f.change(), s.now())
	if err == nil {
		redirect(w, r, "/admin/calendar", "occasion-added")
		return
	}
	if !f.Refuse(err) {
		s.serverError(w, r, err)
		return
	}
	d := &occasionData{Page: s.page(r, "Add a service", "calendar"), Adding: true, Action: "/admin/calendar"}
	d.Page.Form = f
	s.renderAdmin(w, http.StatusUnprocessableEntity, "occasion", d)
}

func (s *Server) occasionReset(w http.ResponseWriter, r *http.Request) {
	s.occasionAct(w, r, "occasion-reset", func(o calendar.Occasion, confirm bool) error {
		return admin.ResetOccasion(r.Context(), s.DB, actor(r), o.Key, confirm, s.now())
	})
}

func (s *Server) occasionRemove(w http.ResponseWriter, r *http.Request) {
	s.occasionAct(w, r, "occasion-removed", func(o calendar.Occasion, confirm bool) error {
		if o.Kind != calendar.KindAdded {
			return errNotAdded
		}
		return admin.RemoveService(r.Context(), s.DB, actor(r), o.Key, confirm, s.now())
	})
}

var errNotAdded = errors.New("web: only an added service can be removed")

// occasionAct runs a one-button calendar action (reset, remove).
func (s *Server) occasionAct(w http.ResponseWriter, r *http.Request, doneKey string, act func(calendar.Occasion, bool) error) {
	o, set, ok := s.findOccasion(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	err := act(o, r.PostFormValue("confirm") == "1")
	switch {
	case err == nil:
		redirect(w, r, "/admin/calendar", doneKey)
	case errors.Is(err, errNotAdded):
		s.occasionPage(w, r, http.StatusConflict, o, set, nil, "Only a service added by hand can be removed. Cancel a rule service instead.")
	case !s.calendarRefusal(w, r, err, nil, func(problem string) {
		s.occasionPage(w, r, http.StatusConflict, o, set, nil, problem)
	}):
		s.serverError(w, r, err)
	}
}

// Ligonier Sunday (CAL-4)

type ligonierData struct {
	Page
	Year int
}

func pathYear(r *http.Request) (int, bool) {
	y, err := strconv.Atoi(r.PathValue("year"))
	return y, err == nil && y >= 2000 && y <= 2199
}

func (s *Server) ligonierPage(w http.ResponseWriter, r *http.Request, status int, year int, f *Form, problem string) {
	d := &ligonierData{Page: s.page(r, fmt.Sprintf("Ligonier Sunday %d", year), "calendar"), Year: year}
	d.Page.Form, d.Problem = f, problem
	s.renderAdmin(w, status, "ligonier", d)
}

func (s *Server) ligonierShow(w http.ResponseWriter, r *http.Request) {
	y, ok := pathYear(r)
	if !ok {
		s.notFound(w, "year")
		return
	}
	lig, err := calendar.Ligonier(r.Context(), s.DB, y)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := newForm("date")
	f.Values["date"] = lig
	s.ligonierPage(w, r, http.StatusOK, y, f, "")
}

func (s *Server) ligonierSave(w http.ResponseWriter, r *http.Request) {
	y, ok := pathYear(r)
	if !ok {
		s.notFound(w, "year")
		return
	}
	f, err := parseForm(w, r, "date")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	err = admin.SetLigonier(r.Context(), s.DB, actor(r), y, f.Get("date"), r.PostFormValue("confirm") == "1", s.now())
	if err == nil {
		redirect(w, r, fmt.Sprintf("/admin/calendar?from=%d-01", y), "ligonier-saved")
		return
	}
	if !s.calendarRefusal(w, r, err, f, func(problem string) {
		code := http.StatusUnprocessableEntity
		if problem != "" {
			code = http.StatusConflict
		}
		s.ligonierPage(w, r, code, y, f, problem)
	}) {
		s.serverError(w, r, err)
	}
}

// The CAL-5 confirmation: what the change would cancel and who would be
// told, with the submitted values carried in hidden fields and one
// button that sends them again with confirm=1. Nothing has changed yet.

type confirmData struct {
	Page
	Action    string
	Hidden    []Option
	Published []lineup.Service
	Men       int
	MovedTo   string
}

func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request, im flow.Impact, f *Form, action string) {
	d := &confirmData{Page: s.page(r, "Confirm the change", "calendar"), Action: action,
		Published: im.Published, Men: im.Men}
	if im.MovedTo != "" {
		d.MovedTo = longDate(im.MovedTo)
	}
	if f != nil {
		for _, k := range f.Order {
			d.Hidden = append(d.Hidden, Option{k, f.Get(k)})
		}
	}
	s.renderAdmin(w, http.StatusOK, "calendar-confirm", d)
}
