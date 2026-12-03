package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// The lineup override screens (GEN-6, STB-7, EVE-10): a page per service
// with its standby list, and a page per position with the changes the
// administrator can make and the position's history (CRC-12).

// OptGroup is a labelled group of choices in a select.
type OptGroup struct {
	Label   string
	Options []Option
}

// lockReason says why a service's lineup can't be changed by hand, or ""
// if it can.
func (s *Server) lockReason(sv lineup.Service) string {
	if sv.Status == lineup.Cancelled {
		return "This service is cancelled, so its lineup can't be changed."
	}
	if starts, err := sv.StartsAt(); err == nil && !s.now().Before(starts) {
		return "This service has started, so its lineup can't be changed."
	}
	if sv.Format == "evening" && sv.Status == lineup.Draft {
		return "This evening lineup is a draft: its elders are picked again from the preacher and pastors entered and the rotation order until it is published, so change those instead."
	}
	return ""
}

// serviceData is one service's lineup page.
type serviceData struct {
	Page
	Svc   adminService
	Lock  string
	Moves []moveForm // STB-7: one per standby man who can be moved in
}

// moveForm moves one standby man into an open position (STB-7).
type moveForm struct {
	Officer string
	ID      int64
	Field   Field
}

func moveField(officerID int64) string { return "move-" + strconv.FormatInt(officerID, 10) }

func (s *Server) findService(w http.ResponseWriter, r *http.Request) (lineup.Service, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "service")
		return lineup.Service{}, false
	}
	sv, err := lineup.GetService(r.Context(), s.DB, id)
	if errors.Is(err, lineup.ErrNotFound) {
		s.notFound(w, r, "service")
		return sv, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return sv, false
	}
	return sv, true
}

func (s *Server) serviceShow(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.findService(w, r)
	if !ok {
		return
	}
	s.servicePage(w, r, http.StatusOK, sv, newForm(), "")
}

func (s *Server) servicePage(w http.ResponseWriter, r *http.Request, status int, sv lineup.Service, f *Form, problem string) {
	a, err := s.serviceDetail(r, sv, nil)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &serviceData{Page: s.page(r, "Lineup: "+fmt.Sprintf("%s, %s", longDate(sv.Date), serviceName(sv)), "lineups"),
		Svc: a, Lock: s.lockReason(sv)}
	d.Form, d.Problem = f, problem
	if d.Lock == "" && sv.Status == lineup.Published {
		var open []Option
		for _, x := range a.Assignments {
			if x.State == lineup.Open {
				open = append(open, Option{strconv.FormatInt(x.ID, 10), fmt.Sprintf("%s (%s)", x.Position.Name(), x.Position.Code)})
			}
		}
		away, err := unavail.Who(r.Context(), s.DB, sv.Date, sv.Slot())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, e := range a.Standby {
			if len(open) == 0 || !e.Officer.Active || away[e.Officer.ID] {
				continue
			}
			key := moveField(e.Officer.ID)
			d.Moves = append(d.Moves, moveForm{Officer: e.Officer.Name, ID: e.Officer.ID,
				Field: Field{Name: "assignment", Key: key, Label: "Move " + e.Officer.Name + " into",
					Options: append([]Option{{"", "Choose an open position"}}, open...),
					Value:   f.Get(key), Error: f.Problems[key]}})
		}
	}
	s.renderAdmin(w, r, status, "service", d)
}

// serviceMove moves a standby man into an open position (STB-7).
func (s *Server) serviceMove(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.findService(w, r)
	if !ok {
		return
	}
	pf, err := parseForm(w, r, "officer", "assignment")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	who, _ := strconv.ParseInt(pf.Get("officer"), 10, 64)
	f := newForm(moveField(who))
	f.Values[moveField(who)] = pf.Get("assignment")
	aid, perr := strconv.ParseInt(pf.Get("assignment"), 10, 64)
	a, err := lineup.GetAssignment(r.Context(), s.DB, aid)
	if perr != nil || errors.Is(err, lineup.ErrNotFound) || (err == nil && a.ServiceID != sv.ID) {
		f.Problems.Add(moveField(who), "Choose an open position from the list.")
		s.servicePage(w, r, http.StatusUnprocessableEntity, sv, f, "")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if on, err := standby.On(r.Context(), s.DB, sv.ID, who); err != nil || !on {
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		s.servicePage(w, r, http.StatusConflict, sv, f, "He is no longer on this service's standby list.")
		return
	}
	_, err = admin.PlaceOfficer(r.Context(), s.DB, actor(r), aid, who, s.now())
	if problem, field, status := overrideProblem(err); status != 0 {
		if field != "" {
			f.Problems.Add(moveField(who), field)
		}
		s.servicePage(w, r, status, sv, f, problem)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/admin/services/%d", sv.ID), "moved")
}

// overrideProblem turns an override's refusal into words: a problem for
// the page banner (with its status), or one for the chosen officer's
// field (422). status is 0 for anything else.
func overrideProblem(err error) (problem, field string, status int) {
	switch {
	case err == nil:
		return "", "", 0
	case errors.Is(err, lineup.ErrNotEligible), errors.Is(err, unavail.ErrUnavailable), errors.Is(err, lineup.ErrAlreadyServing):
		return "", "Choose someone from the list: only an active elder or deacon, available for this service and not already serving in it, can be placed.", http.StatusUnprocessableEntity
	case errors.Is(err, lineup.ErrFilled):
		return "This position has been filled since the page was opened.", "", http.StatusConflict
	case errors.Is(err, lineup.ErrBadState):
		return "This position has changed since the page was opened.", "", http.StatusConflict
	case errors.Is(err, flow.ErrStarted):
		return "This service has started, so its lineup can't be changed.", "", http.StatusConflict
	case errors.Is(err, lineup.ErrServiceCancelled):
		return "This service is cancelled, so its lineup can't be changed.", "", http.StatusConflict
	case errors.Is(err, lineup.ErrEveningDraft):
		return "A draft evening lineup changes only through the preacher and pastors entered and the rotation order.", "", http.StatusConflict
	case errors.Is(err, lineup.ErrPastorSpot):
		return "A pastor's position is changed on the Evening screen.", "", http.StatusConflict
	case errors.Is(err, flow.ErrNotPublished):
		return "Only a published lineup's positions can be marked confirmed.", "", http.StatusConflict
	}
	return "", "", 0
}

// positionData is one position's page: its holder, the changes the
// administrator can make, and its history.
type positionData struct {
	Page
	Svc      lineup.Service
	A        lineup.Assignment
	Name     string // the position, e.g. "Lakeside 1 (L1)"
	Lock     string
	Pastor   bool // a pastor's evening position: changed through the entry
	Chooser  *Field
	Confirm  bool // the holder can be marked confirmed
	History  []historyRow
	Standing string // the holder's state in words
}

// historyRow is one change in a position's history, in words.
type historyRow struct {
	When, What, By string
}

func (s *Server) findPosition(w http.ResponseWriter, r *http.Request) (lineup.Assignment, lineup.Service, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "position")
		return lineup.Assignment{}, lineup.Service{}, false
	}
	a, err := lineup.GetAssignment(r.Context(), s.DB, id)
	if errors.Is(err, lineup.ErrNotFound) {
		s.notFound(w, r, "position")
		return a, lineup.Service{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return a, lineup.Service{}, false
	}
	sv, err := lineup.GetService(r.Context(), s.DB, a.ServiceID)
	if err != nil {
		s.serverError(w, r, err)
		return a, sv, false
	}
	return a, sv, true
}

func (s *Server) positionShow(w http.ResponseWriter, r *http.Request) {
	a, sv, ok := s.findPosition(w, r)
	if !ok {
		return
	}
	s.positionPage(w, r, http.StatusOK, a, sv, newForm("officer"), "")
}

func (s *Server) positionPage(w http.ResponseWriter, r *http.Request, status int, a lineup.Assignment, sv lineup.Service, f *Form, problem string) {
	ctx := r.Context()
	// Show the position as it now stands, whatever was posted.
	if cur, err := lineup.GetAssignment(ctx, s.DB, a.ID); err == nil {
		a = cur
	}
	name := fmt.Sprintf("%s (%s)", a.Position.Name(), a.Position.Code)
	d := &positionData{Page: s.page(r, name+", "+longDate(sv.Date)+", "+serviceName(sv), "lineups"),
		Svc: sv, A: a, Name: name, Lock: s.lockReason(sv)}
	d.Form, d.Problem = f, problem
	switch a.State {
	case lineup.Assigned:
		d.Standing = "Unconfirmed"
	case lineup.Confirmed:
		d.Standing = "Confirmed"
	case lineup.Open:
		d.Standing = "Open"
	default:
		d.Standing = "Cancelled"
	}
	if a.OfficerID != 0 && sv.Format == "evening" {
		if o, err := officer.Get(ctx, s.DB, a.OfficerID); err == nil && o.Office == officer.TE {
			d.Pastor = true
		}
	}
	if d.Lock == "" && !d.Pastor && a.State != lineup.Cancelled {
		label := "Place"
		if a.OfficerID != 0 {
			label = "Replace " + a.Name + " with"
		}
		groups, err := s.candidates(ctx, sv)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Chooser = &Field{Name: "officer", Label: label, Options: []Option{{"", "Choose an officer"}}, Groups: groups,
			Value: f.Get("officer"), Error: f.Problems["officer"]}
		d.Confirm = a.State == lineup.Assigned && sv.Status == lineup.Published
	}
	hs, err := lineup.History(ctx, s.DB, a.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, h := range hs {
		d.History = append(d.History, historyRow{When: eastern(h.At), What: eventWords(h), By: s.actorName(ctx, h.Actor)})
	}
	s.renderAdmin(w, r, status, "position", d)
}

// candidates are who may be placed in a service: active elders and
// deacons available for it and not already serving in it (OFF-2, OFF-4,
// OFF-5, OFF-7), with its standby list first in sign-up order (STB-7).
// In the evening, deacons are a last resort (CRC-4, EVE-12).
func (s *Server) candidates(ctx context.Context, sv lineup.Service) ([]OptGroup, error) {
	as, err := lineup.Assignments(ctx, s.DB, sv.ID)
	if err != nil {
		return nil, err
	}
	in := map[int64]bool{}
	for _, a := range as {
		in[a.OfficerID] = true
	}
	away, err := unavail.Who(ctx, s.DB, sv.Date, sv.Slot())
	if err != nil {
		return nil, err
	}
	can := func(o officer.Officer) bool {
		return o.Active && !away[o.ID] && !in[o.ID] && (o.Office == officer.RE || o.Office == officer.Deacon)
	}
	sb, err := standby.List(ctx, s.DB, sv.ID)
	if err != nil {
		return nil, err
	}
	onList := map[int64]bool{}
	standbyGroup := OptGroup{Label: "On standby"}
	for _, e := range sb {
		if can(e.Officer) {
			standbyGroup.Options = append(standbyGroup.Options, Option{strconv.FormatInt(e.Officer.ID, 10), e.Officer.Name})
			onList[e.Officer.ID] = true
		}
	}
	all, err := officer.List(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	elders, deacons := OptGroup{Label: "Elders"}, OptGroup{Label: "Deacons"}
	if sv.Format == "evening" {
		deacons.Label = "Deacons (a last resort)"
	}
	for _, o := range all {
		if !can(o) || onList[o.ID] {
			continue
		}
		opt := Option{strconv.FormatInt(o.ID, 10), o.Name}
		if o.Office == officer.RE {
			elders.Options = append(elders.Options, opt)
		} else {
			deacons.Options = append(deacons.Options, opt)
		}
	}
	var out []OptGroup
	for _, g := range []OptGroup{standbyGroup, elders, deacons} {
		if len(g.Options) > 0 {
			out = append(out, g)
		}
	}
	return out, nil
}

// eventWords says what one change in a position's history did.
func eventWords(e lineup.Event) string {
	who := e.Name
	if who == "" && e.OfficerID != 0 {
		who = "an officer no longer listed"
	}
	switch {
	case e.From == "" && e.To == lineup.Open:
		return "Created open"
	case e.From == "":
		return "Created with " + who + " (" + stateWord(e.To) + ")"
	case e.To == lineup.Open:
		return who + " left it (it opened)"
	case e.To == lineup.Cancelled:
		return "Cancelled with the service"
	case e.From == lineup.Open:
		return who + " took it (" + stateWord(e.To) + ")"
	case e.To == lineup.Confirmed:
		return who + " confirmed"
	}
	return fmt.Sprintf("%s: %s to %s", who, stateWord(e.From), stateWord(e.To))
}

func stateWord(st string) string {
	switch st {
	case lineup.Assigned:
		return "unconfirmed"
	case lineup.Confirmed:
		return "confirmed"
	case lineup.Open:
		return "open"
	}
	return st
}

// actorName says who made a change, by name (ACC-8 actors).
func (s *Server) actorName(ctx context.Context, actor string) string {
	switch actor {
	case admin.UI:
		return "Administrator (this computer)"
	case lineup.ActorSystem:
		return "Lineup"
	case "cli":
		return "Command line"
	}
	if ref, err := person.ParseRef(actor); err == nil {
		if p, err := person.Lookup(ctx, s.DB, ref); err == nil {
			return p.Name
		}
	}
	return actor
}

// positionChoice reads the chosen officer, refusing an empty choice.
func positionChoice(w http.ResponseWriter, r *http.Request) (*Form, int64, bool) {
	f, err := parseForm(w, r, "officer", "confirm")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return nil, 0, false
	}
	who, err := strconv.ParseInt(f.Get("officer"), 10, 64)
	if err != nil || who <= 0 {
		f.Problems.Add("officer", "Choose an officer from the list.")
		return f, 0, true
	}
	return f, who, true
}

func (s *Server) positionPlace(w http.ResponseWriter, r *http.Request) {
	a, sv, ok := s.findPosition(w, r)
	if !ok {
		return
	}
	f, who, ok := positionChoice(w, r)
	if !ok {
		return
	}
	if len(f.Problems) > 0 {
		s.positionPage(w, r, http.StatusUnprocessableEntity, a, sv, f, "")
		return
	}
	_, err := admin.PlaceOfficer(r.Context(), s.DB, actor(r), a.ID, who, s.now())
	s.afterOverride(w, r, a, sv, f, err, "placed")
}

func (s *Server) positionReplace(w http.ResponseWriter, r *http.Request) {
	a, sv, ok := s.findPosition(w, r)
	if !ok {
		return
	}
	f, who, ok := positionChoice(w, r)
	if !ok {
		return
	}
	if len(f.Problems) > 0 {
		s.positionPage(w, r, http.StatusUnprocessableEntity, a, sv, f, "")
		return
	}
	_, err := admin.RemoveOfficer(r.Context(), s.DB, actor(r), a.ID, who, f.Get("confirm") == "1", s.now())
	s.afterOverride(w, r, a, sv, f, err, "replaced")
}

func (s *Server) positionRemove(w http.ResponseWriter, r *http.Request) {
	a, sv, ok := s.findPosition(w, r)
	if !ok {
		return
	}
	f, err := parseForm(w, r, "confirm")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err = admin.RemoveOfficer(r.Context(), s.DB, actor(r), a.ID, 0, f.Get("confirm") == "1", s.now())
	s.afterOverride(w, r, a, sv, newForm("officer"), err, "removed")
}

func (s *Server) positionConfirm(w http.ResponseWriter, r *http.Request) {
	a, sv, ok := s.findPosition(w, r)
	if !ok {
		return
	}
	if _, err := parseForm(w, r); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err := admin.ConfirmFor(r.Context(), s.DB, actor(r), a.ID, s.now())
	s.afterOverride(w, r, a, sv, newForm("officer"), err, "confirmed-for")
}

// overrideConfirmData shows what removing or replacing a man in a
// published lineup will do, before it is done (GEN-6).
type overrideConfirmData struct {
	Page
	Action   string // the form's action
	Back     string
	Position string
	When     string
	Lines    []string
	Late     bool
	Lead     string
	Officer  string // the replacement's ID, "" for a removal
}

// afterOverride answers an override: the confirmation page, a refusal
// shown on the position page, or a redirect back to it.
func (s *Server) afterOverride(w http.ResponseWriter, r *http.Request, a lineup.Assignment, sv lineup.Service, f *Form, err error, doneKey string) {
	back := fmt.Sprintf("/admin/positions/%d", a.ID)
	var nc *admin.OverrideNeedsConfirm
	if errors.As(err, &nc) {
		d := &overrideConfirmData{Page: s.page(r, "Confirm the change", "lineups"), Action: r.URL.Path, Back: back,
			Position: nc.Override.Position, When: longDate(sv.Date) + ", " + serviceName(sv),
			Lines: nc.Override.Lines, Late: nc.Override.Late, Lead: nc.Override.Lead, Officer: f.Get("officer")}
		s.renderAdmin(w, r, http.StatusOK, "override-confirm", d)
		return
	}
	if problem, field, status := overrideProblem(err); status != 0 {
		if field != "" {
			f.Problems.Add("officer", field)
		}
		s.positionPage(w, r, status, a, sv, f, problem)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, back, doneKey)
}

// serviceName names a service for a heading, e.g. "1st service".
func serviceName(sv lineup.Service) string {
	if sv.Format == "evening" {
		return "evening service"
	}
	if sv.ServiceNo == 2 {
		return "2nd service"
	}
	return "1st service"
}
