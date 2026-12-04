package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// The lineup pages (Stage 7): every published lineup that hasn't
// started, for officers, pastors, viewers and administrators, names only
// (ACC-7). An eligible officer claims an open morning position without
// an offer (CRC-9), and volunteers for or withdraws from standby (STB-1,
// STB-2). A man confirms or releases his own position from his emailed
// links. Plain forms, no script (NFR-2).
//
//	GET  /lineup                                    the published lineups not yet started
//	GET  /lineup/{service}                          one lineup
//	GET  /lineup/{service}/positions/{id}/claim     what claiming it means, and one button (changes nothing)
//	POST /lineup/{service}/positions/{id}/claim     the button
//	POST /lineup/{service}/standby                  volunteer for standby
//	POST /lineup/{service}/standby/withdraw         withdraw

type lineupKey struct{}

// lineupService is the service lineupGuard let him see.
func lineupService(r *http.Request) lineup.Service {
	return r.Context().Value(lineupKey{}).(lineup.Service)
}

// lineupRoute registers a lineup page behind lineupGuard and notes its
// pattern for the ACC-1 route table test.
func (s *Server) lineupRoute(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	s.routes = append(s.routes, route{pattern, routeLineup})
	cop := http.NewCrossOriginProtection()
	mux.Handle(pattern, cop.Handler(s.signedIn(s.lineupGuard(h))))
}

// lineupGuard lets in anyone who may view lineups (SPEC §4). For a
// service in the path, it must be published (anything else is "not
// found", so a draft's existence isn't shown), and the person must see
// it: a deacon sees an evening service only while he serves in it or
// leads it (ACC-2, EVE-12).
func (s *Server) lineupGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := user(r)
		if !access.Allowed(u.Roles, access.ViewLineup) {
			s.forbidden(w, r, "This page is for officers",
				"You're signed in, but the lineups are only for officers, pastors, viewers and administrators.")
			return
		}
		if r.PathValue("service") == "" {
			h.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		id, ok := pathID(r, "service")
		if !ok {
			s.notFound(w, r, "That service")
			return
		}
		sv, err := lineup.GetService(ctx, s.DB, id)
		if errors.Is(err, lineup.ErrNotFound) || (err == nil && sv.Status != lineup.Published) {
			s.notFound(w, r, "That service")
			return
		}
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		sees, err := access.SeesService(ctx, s.DB, u.Person.Ref, sv.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if !sees {
			s.forbidden(w, r, "This lineup is closed to you",
				"Deacons see an evening service only when they serve in it or lead it.")
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(ctx, lineupKey{}, sv)))
	})
}

// lineupRoutes are the lineup pages' routes, each behind lineupGuard.
func (s *Server) lineupRoutes(mux *http.ServeMux) {
	s.lineupRoute(mux, "GET /lineup", s.lineups)
	s.lineupRoute(mux, "GET /lineup/{service}", s.lineupShow)
	s.lineupRoute(mux, "GET /lineup/{service}/positions/{id}/claim", s.lineupClaimPage)
	s.lineupRoute(mux, "POST /lineup/{service}/positions/{id}/claim", s.lineupClaim)
	s.lineupRoute(mux, "POST /lineup/{service}/standby", s.lineupJoin)
	s.lineupRoute(mux, "POST /lineup/{service}/standby/withdraw", s.lineupWithdraw)
}

// officerOf is the signed-in officer, if he is one.
func (s *Server) officerOf(r *http.Request) (officer.Officer, bool, error) {
	u := user(r)
	if u.Person.Ref.Kind != person.Officer {
		return officer.Officer{}, false, nil
	}
	o, err := officer.Get(r.Context(), s.DB, u.Person.Ref.ID)
	return o, err == nil, err
}

// started reports whether a service has started by now.
func (s *Server) started(sv lineup.Service) bool {
	starts, err := sv.StartsAt()
	return err == nil && !s.now().Before(starts)
}

// lineupEntry is one service on the list of lineups.
type lineupEntry struct {
	Service lineup.Service
	Open    int    // open positions
	Yours   string // the position code he holds, if any
	Standby bool   // he is on its standby list
}

type lineupDay struct {
	Date     string // e.g. "Sunday, January 3, 2027"
	Services []lineupEntry
}

type lineupsData struct {
	Page
	Days    []lineupDay
	Officer bool
}

// lineups lists the published lineups that haven't started, by date,
// that this person may see (ACC-2).
func (s *Server) lineups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := user(r)
	ss, err := lineup.UpcomingServices(ctx, s.DB, s.now().In(lineup.Zone).Format(lineup.DateLayout))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	// By date and start time, so an evening service follows the morning.
	sort.SliceStable(ss, func(i, j int) bool {
		if ss[i].Date != ss[j].Date {
			return ss[i].Date < ss[j].Date
		}
		return ss[i].StartTime < ss[j].StartTime
	})
	d := &lineupsData{Page: s.page(r, "Lineups", ""), Officer: u.Person.Ref.Kind == person.Officer}
	for _, sv := range ss {
		if sv.Status != lineup.Published || s.started(sv) {
			continue
		}
		if ok, err := access.SeesService(ctx, s.DB, u.Person.Ref, sv.ID); err != nil {
			s.serverError(w, r, err)
			return
		} else if !ok {
			continue
		}
		as, err := lineup.Assignments(ctx, s.DB, sv.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		e := lineupEntry{Service: sv}
		for _, a := range as {
			if a.State == lineup.Open {
				e.Open++
			}
			if u.Person.Ref.Kind == person.Officer && a.OfficerID == u.Person.Ref.ID && a.State != lineup.Cancelled {
				e.Yours = a.Position.Code
			}
		}
		if u.Person.Ref.Kind == person.Officer {
			if e.Standby, err = standby.On(ctx, s.DB, sv.ID, u.Person.Ref.ID); err != nil {
				s.serverError(w, r, err)
				return
			}
		}
		day := longDate(sv.Date)
		if n := len(d.Days); n == 0 || d.Days[n-1].Date != day {
			d.Days = append(d.Days, lineupDay{Date: day})
		}
		d.Days[len(d.Days)-1].Services = append(d.Days[len(d.Days)-1].Services, e)
	}
	s.renderAdmin(w, r, http.StatusOK, "lineups", d)
}

// lineupRow is one position on a lineup page (GEN-7): the man, his
// status, and Claim where this officer may claim it (CRC-9).
type lineupRow struct {
	A     lineup.Assignment
	You   bool
	Claim bool
}

type lineupData struct {
	Page
	Service   lineup.Service
	Rows      []lineupRow
	Standby   []string // names, in sign-up order
	Cap       int
	Officer   bool // signed in as an officer
	OnStandby bool
	CanJoin   bool
	Frozen    bool // past the deadline: no claims
	Started   bool
}

func (d *lineupData) When() string { return longDate(d.Service.Date) + ", " + serviceName(d.Service) }

// lineupShow is one lineup, names only (ACC-7). Opening it changes
// nothing (ACC-5).
func (s *Server) lineupShow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sv := lineupService(r)
	d := &lineupData{Page: s.page(r, "", ""), Service: sv, Cap: standby.Cap(sv.Format), Started: s.started(sv)}
	d.Title = fmt.Sprintf("Lineup: %s, %s", serviceName(sv), longDate(sv.Date))
	o, isOfficer, err := s.officerOf(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Officer = isOfficer
	deadline, err := notice.Deadline(ctx, s.DB, sv)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Frozen = sv.Frozen() || !s.now().Before(deadline)
	as, err := lineup.Assignments(ctx, s.DB, sv.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, a := range as {
		if a.State == lineup.Cancelled {
			continue
		}
		row := lineupRow{A: a, You: isOfficer && a.OfficerID == o.ID}
		if isOfficer && a.State == lineup.Open && !d.Frozen {
			if err := flow.CanClaim(ctx, s.DB, sv, a, o, s.now()); err == nil {
				row.Claim = true
			}
		}
		d.Rows = append(d.Rows, row)
	}
	sb, err := standby.List(ctx, s.DB, sv.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, e := range sb {
		d.Standby = append(d.Standby, e.Officer.Name)
		if isOfficer && e.Officer.ID == o.ID {
			d.OnStandby = true
		}
	}
	if isOfficer && !d.OnStandby {
		d.CanJoin = standby.CanJoin(ctx, s.DB, sv, o, s.now()) == nil
	}
	s.renderAdmin(w, r, http.StatusOK, "lineup", d)
}

// lineupPosition loads a position of the guarded service.
func (s *Server) lineupPosition(w http.ResponseWriter, r *http.Request) (lineup.Assignment, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "That position")
		return lineup.Assignment{}, false
	}
	a, err := lineup.GetAssignment(r.Context(), s.DB, id)
	if errors.Is(err, lineup.ErrNotFound) || (err == nil && a.ServiceID != lineupService(r).ID) {
		s.notFound(w, r, "That position")
		return a, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return a, false
	}
	return a, true
}

// claimPageData is the claim confirmation, and the page after a claim
// that someone else won (CRC-8).
type claimPageData struct {
	Page
	Service  lineup.Service
	Detail   *notice.Notice
	Position lineup.Assignment
	Body     string
	Standby  bool // offer standby instead (the filled page)
	BackHref string
}

func (s *Server) claimDetail(r *http.Request, a lineup.Assignment) *notice.Notice {
	sv := lineupService(r)
	starts, _ := sv.StartsAt()
	return &notice.Notice{To: user(r).Person, Service: sv, StartsAt: starts, Position: a.Position}
}

// lineupClaimPage says what claiming a position means, with one button
// (CRC-9). Opening it changes nothing (ACC-5). If it can't be claimed
// now, it says why instead.
func (s *Server) lineupClaimPage(w http.ResponseWriter, r *http.Request) {
	a, ok := s.lineupPosition(w, r)
	if !ok {
		return
	}
	o, isOfficer, err := s.officerOf(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isOfficer {
		s.notOfficer(w, r)
		return
	}
	if err := flow.CanClaim(r.Context(), s.DB, lineupService(r), a, o, s.now()); err != nil {
		s.claimProblem(w, r, a, o, err)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "lineup-claim", &claimPageData{Page: s.page(r, "Take this open position", ""),
		Service: lineupService(r), Detail: s.claimDetail(r, a), Position: a, BackHref: lineupHref(r)})
}

// lineupClaim claims the position (CRC-9): first claim wins (CRC-8), and
// it is confirmed at once (CRC-1).
func (s *Server) lineupClaim(w http.ResponseWriter, r *http.Request) {
	a, ok := s.lineupPosition(w, r)
	if !ok {
		return
	}
	o, isOfficer, err := s.officerOf(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isOfficer {
		s.notOfficer(w, r)
		return
	}
	if _, err := flow.ClaimFromLineup(r.Context(), s.DB, a.ID, o.ID, s.now()); err != nil {
		cur, gerr := lineup.GetAssignment(r.Context(), s.DB, a.ID)
		if gerr != nil {
			s.serverError(w, r, gerr)
			return
		}
		s.claimProblem(w, r, cur, o, err)
		return
	}
	// To the top, where the banner says his email is on its way; his row
	// below shows the position as his.
	http.Redirect(w, r, fmt.Sprintf("/lineup/%d?done=claimed", a.ServiceID), http.StatusSeeOther)
}

// lineupHref is the guarded service's lineup page.
func lineupHref(r *http.Request) string { return fmt.Sprintf("/lineup/%d", lineupService(r).ID) }

// claimProblem explains a claim that can't be made, in the words the
// claim link's pages use. A position someone else took is "filled",
// without a name, with standby offered if there's room (CRC-8).
func (s *Server) claimProblem(w http.ResponseWriter, r *http.Request, a lineup.Assignment, o officer.Officer, err error) {
	sv := lineupService(r)
	back := lineupHref(r)
	msg := func(status int, heading, body string) {
		s.renderAdmin(w, r, status, "account-message", &accountMessage{Page: s.page(r, heading, ""),
			Body: body, LinkHref: back, LinkText: "Back to the lineup"})
	}
	switch {
	case errors.Is(err, lineup.ErrFilled) && a.OfficerID == o.ID:
		msg(http.StatusOK, "This position is yours", "You already hold this position. Your email about it has your guide and a link to release it, if you must.")
	case errors.Is(err, lineup.ErrFilled):
		d := &claimPageData{Page: s.page(r, "This position has been filled", ""), Service: sv,
			Detail: s.claimDetail(r, a), Position: a, BackHref: back,
			Body: "Another officer claimed it first. Thank you for offering."}
		if standby.CanJoin(r.Context(), s.DB, sv, o, s.now()) == nil {
			d.Standby = true
			d.Body += " This service could still use a standby man: if a position opens, standby men are offered it first."
		}
		s.renderAdmin(w, r, http.StatusOK, "lineup-filled", d)
	case errors.Is(err, lineup.ErrFrozen):
		msg(http.StatusConflict, "Claims have closed", "The deadline has passed and the lineup is now final, so positions can't be claimed. The day-of lead fills any open position. Thank you for offering.")
	case errors.Is(err, lineup.ErrAlreadyServing):
		msg(http.StatusConflict, "You're serving in this service", "You already have a position in this service, so you can't take a second one.")
	case errors.Is(err, unavail.ErrUnavailable):
		msg(http.StatusConflict, "You're marked unavailable", "The administrator has you down as unavailable for this service, so you can't take a position or stand by in it. If that has changed, please tell the church office.")
	case errors.Is(err, lineup.ErrServiceCancelled):
		msg(http.StatusGone, "Service cancelled", "This service has been cancelled.")
	case errors.Is(err, flow.ErrCannotClaim):
		body := "Only elders and deacons claim open morning positions."
		if sv.Format == "evening" {
			body = "Open evening positions are offered to standby men and then to the elders by email, not claimed from the lineup."
		}
		msg(http.StatusConflict, "This position isn't open to you", body)
	default:
		s.serverError(w, r, err)
	}
}

// notOfficer refuses a change to someone who isn't an officer: viewers
// and staff only look (OFF-9).
func (s *Server) notOfficer(w http.ResponseWriter, r *http.Request) {
	s.forbidden(w, r, "Only officers serve", "Viewers and staff can see the lineups but not claim a position or stand by.")
}

// lineupJoin puts the signed-in officer on the service's standby list
// (STB-1), with his confirmation email and any current offer (STB-5).
func (s *Server) lineupJoin(w http.ResponseWriter, r *http.Request) {
	s.lineupStandby(w, r, true)
}

// lineupWithdraw takes him off it (STB-2).
func (s *Server) lineupWithdraw(w http.ResponseWriter, r *http.Request) {
	s.lineupStandby(w, r, false)
}

func (s *Server) lineupStandby(w http.ResponseWriter, r *http.Request, join bool) {
	sv := lineupService(r)
	o, isOfficer, err := s.officerOf(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isOfficer {
		s.notOfficer(w, r)
		return
	}
	key := "standby-joined"
	if join {
		err = flow.JoinStandby(r.Context(), s.DB, sv.ID, o.ID, s.now())
	} else {
		key = "standby-withdrawn"
		err = flow.WithdrawStandby(r.Context(), s.DB, sv.ID, o.ID, s.now())
	}
	back := lineupHref(r)
	msg := func(status int, heading, body string) {
		s.renderAdmin(w, r, status, "account-message", &accountMessage{Page: s.page(r, heading, ""),
			Body: body, LinkHref: back, LinkText: "Back to the lineup"})
	}
	switch {
	case err == nil:
		http.Redirect(w, r, back+"?done="+key+"#standby", http.StatusSeeOther)
	case errors.Is(err, standby.ErrAlready):
		msg(http.StatusOK, "Already on standby", "You're on standby for this service. Thank you.")
	case errors.Is(err, standby.ErrNotOnList):
		msg(http.StatusOK, "Not on standby", "You're not on standby for this service, so there's nothing to withdraw.")
	case errors.Is(err, standby.ErrFull):
		msg(http.StatusConflict, "Standby is full", "Thank you for offering. This service already has all the standby men it needs.")
	case errors.Is(err, standby.ErrServing):
		msg(http.StatusConflict, "You're serving in this service", "You already have a position in this service, so you can't also stand by for it.")
	case errors.Is(err, unavail.ErrUnavailable):
		msg(http.StatusConflict, "You're marked unavailable", "The administrator has you down as unavailable for this service, so you can't stand by in it.")
	case errors.Is(err, standby.ErrIneligible):
		msg(http.StatusConflict, "Standby isn't open to you", "Elders and deacons stand by for morning services, and elders for evening ones.")
	case errors.Is(err, standby.ErrClosed), errors.Is(err, lineup.ErrServiceCancelled):
		msg(http.StatusConflict, "Standby has closed", "This service has started or been cancelled.")
	default:
		s.serverError(w, r, err)
	}
}
