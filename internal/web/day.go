package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
)

// The day-of view (DAY-2, DAY-3, STB-6, STB-7): a page per service for
// its day-of lead, used on a phone in the sanctuary. It opens at the
// deadline and closes at midnight at the end of the service day. The
// lead and administrators check men in, call or text them, and change
// positions; viewers see it read-only, names only (ACC-7). Plain forms,
// no script (NFR-2).

// dayCtx is what dayGuard found: the service, where it stands, and
// whether this person may act and see phone numbers.
type dayCtx struct {
	Service lineup.Service
	Phase   dayof.Phase
	Opens   time.Time
	Full    bool // the lead or an administrator: acts, sees mobiles
}

type dayKey struct{}

func dayOf(r *http.Request) dayCtx { return r.Context().Value(dayKey{}).(dayCtx) }

// dayRoute registers a day-of view handler behind dayGuard and notes its
// pattern for the ACC-1 route table test.
func (s *Server) dayRoute(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	s.routes = append(s.routes, route{pattern, routeDay})
	cop := http.NewCrossOriginProtection()
	mux.Handle(pattern, cop.Handler(s.signedIn(s.dayGuard(h))))
}

// dayGuard lets in, for the service in the path (ACC-1, ACC-7):
//   - its day-of lead, to act;
//   - an administrator past the authenticator-app step, to act;
//   - a viewer, to look only (a POST is refused);
//
// and refuses anyone else, other officers included. The actor is the
// signed-in person (REC-1).
func (s *Server) dayGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		u := user(r)
		id, ok := pathID(r, "service")
		if !ok {
			s.notFound(w, r, "That service")
			return
		}
		sv, err := lineup.GetService(ctx, s.DB, id)
		if errors.Is(err, lineup.ErrNotFound) {
			s.notFound(w, r, "That service")
			return
		}
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		lead, err := dayof.Leads(ctx, s.DB, u.Person.Ref, sv.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		var full bool
		switch {
		case u.Admin():
			if !u.Session.MFA {
				http.Redirect(w, r, s.mfaURL(r, u), http.StatusSeeOther)
				return
			}
			full = true
			ctx = context.WithValue(ctx, actorKey{}, admin.Actor{By: u.Person.Ref.String()})
		case lead:
			full = true
			ctx = context.WithValue(ctx, actorKey{}, admin.Actor{By: u.Person.Ref.String()})
		case slices.Contains(u.Roles, access.Viewer):
			if r.Method != http.MethodGet {
				s.forbidden(w, r, "This page is for the service's day-of lead",
					"Viewers can see this page but not change it.")
				return
			}
		default:
			s.forbidden(w, r, "This page is for the service's day-of lead",
				"You're signed in, but this page is only for the day-of lead of this service and Lineup's administrators.")
			return
		}
		phase, opens, err := dayof.Window(ctx, s.DB, sv, s.now())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		ctx = context.WithValue(ctx, dayKey{}, dayCtx{Service: sv, Phase: phase, Opens: opens, Full: full})
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// dayRow is one position on the day-of view.
type dayRow struct {
	A      lineup.Assignment
	Here   bool
	Mobile string // "" unless the viewer may see it (ACC-7)
	Pastor bool   // an evening pastor: changed on the Evening screen
}

// dayMan is one standby man on the day-of view.
type dayMan struct {
	Officer officer.Officer
	Here    bool
	Mobile  string
}

type dayData struct {
	Page
	dayCtx
	Lead    string
	Rows    []dayRow
	Standby []dayMan
	Here    int // men checked in
	Today   bool
	Change  bool // positions can be changed now
}

func (d *dayData) When() string { return longDate(d.Service.Date) + ", " + serviceName(d.Service) }

func (s *Server) dayPage(r *http.Request, title string) dayData {
	dc := dayOf(r)
	return dayData{Page: s.page(r, title, ""), dayCtx: dc, Today: dc.Phase == dayof.Day,
		Change: dc.Full && (dc.Phase == dayof.Open || dc.Phase == dayof.Day)}
}

// dayShow is the check-in view (DAY-2): every position with the man, his
// status and his check-in mark, then the standby list in sign-up order
// (STB-6). Opening it changes nothing (ACC-5).
func (s *Server) dayShow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.dayPage(r, "")
	d.Title = fmt.Sprintf("Day-of view: %s, %s", serviceName(d.Service), longDate(d.Service.Date))
	if lead, err := dayof.Lead(ctx, s.DB, d.Service.ID); err == nil {
		d.Lead = lead.Name
	} else if !errors.Is(err, dayof.ErrNoLead) {
		s.serverError(w, r, err)
		return
	}
	if d.Phase == dayof.Before || d.Phase == dayof.Closed {
		s.renderAdmin(w, r, http.StatusOK, "day", &d)
		return
	}
	here, err := checkin.ForService(ctx, s.DB, d.Service.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Here = len(here)
	as, err := lineup.Assignments(ctx, s.DB, d.Service.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, a := range as {
		if a.State == lineup.Cancelled {
			continue
		}
		row := dayRow{A: a, Here: a.OfficerID != 0 && here[a.OfficerID]}
		if a.OfficerID != 0 {
			o, err := officer.Get(ctx, s.DB, a.OfficerID)
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			row.Pastor = d.Service.Format == "evening" && o.Office == officer.TE
			if d.Full {
				row.Mobile = o.Mobile
			}
		}
		d.Rows = append(d.Rows, row)
	}
	sb, err := standby.List(ctx, s.DB, d.Service.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, e := range sb {
		m := dayMan{Officer: e.Officer, Here: here[e.Officer.ID]}
		if d.Full {
			m.Mobile = e.Officer.Mobile
		}
		d.Standby = append(d.Standby, m)
	}
	s.renderAdmin(w, r, http.StatusOK, "day", &d)
}

// dayClosed answers a change outside the window.
func (s *Server) dayClosed(w http.ResponseWriter, r *http.Request) {
	d := s.dayPage(r, "Not open")
	d.Problem = "The day-of view isn't open for changes now: it opens at the deadline and closes at the end of the service day."
	s.renderAdmin(w, r, http.StatusConflict, "account-message", &accountMessage{Page: d.Page,
		Body: "Nothing was changed.", LinkHref: fmt.Sprintf("/day/%d", d.Service.ID), LinkText: "Back to the day-of view"})
}

// inService reports whether a man holds a position in the service or is
// on its standby list: only they are checked in.
func (s *Server) inService(ctx context.Context, serviceID, officerID int64) (bool, error) {
	if ok, err := standby.Serving(ctx, s.DB, serviceID, officerID); err != nil || ok {
		return ok, err
	}
	return standby.On(ctx, s.DB, serviceID, officerID)
}

// dayHere sets or clears a man's check-in mark, on the service day only
// (DAY-2). It isn't recorded in the lineup's history (DAY-5).
func (s *Server) dayHere(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dc := dayOf(r)
	if dc.Phase != dayof.Day {
		s.dayClosed(w, r)
		return
	}
	f, err := parseForm(w, r, "officer", "on")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	who, err := strconv.ParseInt(f.Get("officer"), 10, 64)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if ok, err := s.inService(ctx, dc.Service.ID, who); err != nil {
		s.serverError(w, r, err)
		return
	} else if !ok {
		s.notFound(w, r, "That man in this service")
		return
	}
	key := "checked-in"
	if f.Get("on") == "1" {
		err = checkin.Mark(ctx, s.DB, dc.Service.ID, who, actor(r).By, s.now())
	} else {
		key = "check-cleared"
		err = checkin.Clear(ctx, s.DB, dc.Service.ID, who)
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	dayBack(w, r, dc.Service.ID, key, fmt.Sprintf("o%d", who))
}

// dayBack returns to the day-of view at the row just changed, so the
// phone keeps its place.
func dayBack(w http.ResponseWriter, r *http.Request, serviceID int64, doneKey, anchor string) {
	http.Redirect(w, r, fmt.Sprintf("/day/%d?done=%s#%s", serviceID, doneKey, anchor), http.StatusSeeOther)
}

// dayChoice is one button on a chooser page: a man for a position, or a
// position for a man.
type dayChoice struct {
	Position int64 // assignment ID
	Officer  int64 // 0 to leave it empty
	Label    string
	Note     string
}

type dayChooseData struct {
	dayData
	Heading string
	Intro   string
	Groups  []dayGroup
}

type dayGroup struct {
	Label   string
	Choices []dayChoice
}

// dayAssignment loads a position of the guarded service.
func (s *Server) dayAssignment(w http.ResponseWriter, r *http.Request) (lineup.Assignment, bool) {
	dc := dayOf(r)
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "That position")
		return lineup.Assignment{}, false
	}
	a, err := lineup.GetAssignment(r.Context(), s.DB, id)
	if errors.Is(err, lineup.ErrNotFound) || (err == nil && a.ServiceID != dc.Service.ID) {
		s.notFound(w, r, "That position")
		return a, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return a, false
	}
	return a, true
}

// dayPosition is the chooser for one position (DAY-3): a button for each
// man who may take it, standby men first, and one to leave it empty.
// One tap on a button makes the change (on the service day).
func (s *Server) dayPosition(w http.ResponseWriter, r *http.Request) {
	a, ok := s.dayAssignment(w, r)
	if !ok {
		return
	}
	s.dayPositionPage(w, r, http.StatusOK, a, "")
}

func (s *Server) dayPositionPage(w http.ResponseWriter, r *http.Request, status int, a lineup.Assignment, problem string) {
	d := &dayChooseData{dayData: s.dayPage(r, "Change "+a.Position.Code)}
	d.Problem = problem
	d.Heading = fmt.Sprintf("Who serves at %s (%s)?", a.Position.Name(), a.Position.Code)
	if !d.Change {
		s.renderAdmin(w, r, status, "day-choose", d)
		return
	}
	if a.OfficerID != 0 {
		d.Intro = a.Name + " serves here now. Choose who takes his place, or leave it empty."
	} else {
		d.Intro = "This position is open. Choose who serves here."
	}
	gs, err := s.candidates(r.Context(), d.Service)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, g := range gs {
		if d.Service.Format == "evening" && g.Label != "On standby" && g.Label != "Elders" {
			continue // deacons serve in the evening only by the administrator's override (EVE-12)
		}
		dg := dayGroup{Label: g.Label}
		for _, o := range g.Options {
			id, _ := strconv.ParseInt(o.Value, 10, 64)
			dg.Choices = append(dg.Choices, dayChoice{Position: a.ID, Officer: id, Label: o.Label})
		}
		if len(dg.Choices) > 0 {
			d.Groups = append(d.Groups, dg)
		}
	}
	if a.OfficerID != 0 {
		d.Groups = append(d.Groups, dayGroup{Label: "Nobody", Choices: []dayChoice{{Position: a.ID, Label: "Leave it empty"}}})
	}
	s.renderAdmin(w, r, status, "day-choose", d)
}

// dayStandby is the chooser for a standby man (STB-7): a button for each
// position he could take, open ones first.
func (s *Server) dayStandby(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dc := dayOf(r)
	who, ok := pathID(r, "officer")
	if !ok {
		s.notFound(w, r, "That man")
		return
	}
	on, err := standby.On(ctx, s.DB, dc.Service.ID, who)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !on {
		s.notFound(w, r, "That man on this service's standby list")
		return
	}
	o, err := officer.Get(ctx, s.DB, who)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &dayChooseData{dayData: s.dayPage(r, "Put "+o.Name+" in a position")}
	d.Heading = "Where does " + o.Name + " serve?"
	if d.Change {
		d.Intro = "Choose a position. In a filled one he takes the place of the man there."
		as, err := lineup.Assignments(ctx, s.DB, dc.Service.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		open, filled := dayGroup{Label: "Open positions"}, dayGroup{Label: "Filled positions"}
		for _, a := range as {
			label := fmt.Sprintf("%s (%s)", a.Position.Name(), a.Position.Code)
			switch a.State {
			case lineup.Open:
				open.Choices = append(open.Choices, dayChoice{Position: a.ID, Officer: who, Label: label})
			case lineup.Assigned, lineup.Confirmed:
				if h, err := officer.Get(ctx, s.DB, a.OfficerID); err != nil || (dc.Service.Format == "evening" && h.Office == officer.TE) {
					if err != nil {
						s.serverError(w, r, err)
						return
					}
					continue
				}
				filled.Choices = append(filled.Choices, dayChoice{Position: a.ID, Officer: who, Label: label, Note: "in place of " + a.Name})
			}
		}
		for _, g := range []dayGroup{open, filled} {
			if len(g.Choices) > 0 {
				d.Groups = append(d.Groups, g)
			}
		}
	}
	s.renderAdmin(w, r, http.StatusOK, "day-choose", d)
}

type dayConfirmData struct {
	dayData
	Action   string
	Position string
	Lines    []string
	Officer  int64
}

// dayMove makes a change from the day-of view (DAY-3, STB-7): officer in
// the position (0 leaves it empty). Before the service day a removal or
// replacement is shown first; on the day it is made at once.
func (s *Server) dayMove(w http.ResponseWriter, r *http.Request) {
	dc := dayOf(r)
	if !dc.Full || (dc.Phase != dayof.Open && dc.Phase != dayof.Day) {
		s.dayClosed(w, r)
		return
	}
	a, ok := s.dayAssignment(w, r)
	if !ok {
		return
	}
	f, err := parseForm(w, r, "officer", "confirm")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	who, err := strconv.ParseInt(f.Get("officer"), 10, 64)
	if f.Get("officer") == "" {
		who, err = 0, nil
	}
	if err != nil || who < 0 {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	ov, err := admin.LeadMove(r.Context(), s.DB, actor(r), a.ID, who, f.Get("confirm") == "1", s.now())
	var nc *admin.OverrideNeedsConfirm
	switch {
	case errors.As(err, &nc):
		d := &dayConfirmData{dayData: s.dayPage(r, "Confirm the change"), Action: r.URL.Path,
			Position: nc.Override.Position, Lines: nc.Override.Lines, Officer: who}
		s.renderAdmin(w, r, http.StatusOK, "day-confirm", d)
		return
	case errors.Is(err, flow.ErrNotOpen):
		s.dayClosed(w, r)
		return
	case errors.Is(err, flow.ErrNoChange):
		dayBack(w, r, dc.Service.ID, "", fmt.Sprintf("p%d", a.ID))
		return
	}
	if problem, field, status := overrideProblem(err); status != 0 {
		if field != "" {
			problem = "That man can't serve here: he may be unavailable, or already serving in this service. Choose someone else."
		}
		cur, gerr := lineup.GetAssignment(r.Context(), s.DB, a.ID)
		if gerr != nil {
			s.serverError(w, r, gerr)
			return
		}
		s.dayPositionPage(w, r, status, cur, problem)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	key := "day-changed"
	if ov.Day {
		key = "day-changed-today"
	}
	dayBack(w, r, dc.Service.ID, key, fmt.Sprintf("p%d", a.ID))
}

// leadServices are the services an officer leads whose day-of view is
// open or about to be, for My page.
func (s *Server) leadServices(ctx context.Context, p person.Ref) ([]lineup.Service, error) {
	if p.Kind != person.Officer {
		return nil, nil
	}
	return dayof.LeadsOf(ctx, s.DB, p.ID, s.now().In(lineup.Zone).Format(lineup.DateLayout))
}

// dayRoutes are the day-of view's routes, each behind dayGuard.
func (s *Server) dayRoutes(mux *http.ServeMux) {
	s.dayRoute(mux, "GET /day/{service}", s.dayShow)
	s.dayRoute(mux, "POST /day/{service}/here", s.dayHere)
	s.dayRoute(mux, "GET /day/{service}/positions/{id}", s.dayPosition)
	s.dayRoute(mux, "POST /day/{service}/positions/{id}/move", s.dayMove)
	s.dayRoute(mux, "GET /day/{service}/standby/{officer}", s.dayStandby)
}

// hereArgs is the "here" template's data: one man's check-in mark, and
// the button that sets or clears it for the lead.
type hereArgs struct {
	CSRF             string
	Service, Officer int64
	Name             string
	Here, Full       bool
}
