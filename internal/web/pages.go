package web

import (
	"database/sql"
	"errors"
	"html/template"
	"net/http"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/guide"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// guideData is a position guide page.
type guideData struct {
	Title  string
	Guide  guide.Guide
	Detail *notice.Notice // the position and its trays; nil for standby
}

// guide shows a position's written guide (GEN-9): its trays, the part
// it shares with similar positions, then its own part. /guide/standby is
// the guide for standing by. Anyone with the link may read a guide, so
// it never names anyone.
func (s *Server) guide(w http.ResponseWriter, r *http.Request) {
	g, err := guide.For(r.Context(), s.DB, r.PathValue("code"))
	if errors.Is(err, guide.ErrNoPart) {
		s.message(w, http.StatusNotFound, messageData{Heading: "No such position",
			Body: "There is no position with that number.", Tone: "warn"})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := guideData{Title: "Guide for standing by", Guide: g}
	if g.Position != nil {
		d.Detail = &notice.Notice{Position: *g.Position}
		d.Title = "Position guide: " + d.Detail.PositionName()
	}
	s.render(w, http.StatusOK, "guide", d)
}

// adminService is one service on the administrator page.
type adminService struct {
	Service     lineup.Service
	Detail      notice.Notice
	Assignments []lineup.Assignment
	Confirmed   int
	Unconfirmed int
	Open        int
	Next        *scheduler.Job // the next scheduled job, if any

	Standby       []standby.Entry  // in sign-up order (STB-6)
	StandbyTarget int              // STB-4
	Offers        []adminOpening   // positions being offered (CRC-3 to CRC-6)
	Away          map[int64]string // open positions whose base-roster man is unavailable (GEN-2), by assignment

	Evening  bool           // an evening service (EVE-11)
	Preacher string         // evening: the preacher, "a guest preacher", or "" if not entered
	Deacons  map[int64]bool // evening: officers placed who are deacons (EVE-12)
	Pastors  map[int64]bool // evening: officers placed who are pastors (changed through the entry)
}

// AwayName is the base-roster man unavailable for an open position, or "".
func (a adminService) AwayName(assignmentID int64) string { return a.Away[assignmentID] }

// adminOpening is an open position being offered, for the admin page.
type adminOpening struct {
	Code string
	Tier int
	Next string // when the next tier goes out, Eastern; "" if none
	Note string
}

// Tel is a tap-to-call link for a stored mobile number, which is in
// E.164 form, checked on entry (OFF-1). Administrators may see contacts
// (ACC-7); this page is for a signed-in administrator only.
func (adminData) Tel(mobile string) template.URL { return template.URL("tel:" + mobile) }

// NextDue is when the next job runs, e.g. "Wed Dec 30, 9:00 am".
func (a adminService) NextDue() string {
	if a.Next == nil {
		return ""
	}
	return a.Next.DueAt.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm")
}

type adminData struct {
	Page
	Missing  string // set on the "not found" page: what wasn't found
	Services []adminService
	Outbox   map[string]int
	Alerts   []alert.Alert // open alerts (NFR-10)
	Paused   bool          // outgoing messages held (NFR-9)
}

// AlertTime is when an alert was raised, Eastern.
func (adminData) AlertTime(a alert.Alert) string {
	return a.CreatedAt.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm")
}

// admin shows every upcoming lineup with each position's man, status and
// trays (GEN-7), and how the outbox stands. Local only; see localOnly.
func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	today := s.now().In(lineup.Zone).Format(lineup.DateLayout)
	ss, err := lineup.UpcomingServices(ctx, s.DB, today)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := adminData{Page: s.page(r, "Lineups", "lineups"), Outbox: map[string]int{}}
	js, err := scheduler.List(ctx, s.DB, today)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	next := map[int64]*scheduler.Job{}
	for i, j := range js {
		if j.Status == scheduler.Pending && next[j.Service.ID] == nil {
			next[j.Service.ID] = &js[i]
		}
	}
	if d.Alerts, err = alert.Open(ctx, s.DB); err != nil {
		s.serverError(w, r, err)
		return
	}
	set, err := settings.Load(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Paused = set.Paused
	for _, sv := range ss {
		a, err := s.serviceDetail(r, sv, next[sv.ID])
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Services = append(d.Services, a)
	}
	if err := outboxCounts(r, s.DB, d.Outbox); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "admin", &d)
}

// serviceDetail gathers one service's lineup for the admin pages: each
// position with its man and status (GEN-7), counts, the evening details,
// why positions are open, the standby list and the offers being made.
func (s *Server) serviceDetail(r *http.Request, sv lineup.Service, next *scheduler.Job) (adminService, error) {
	ctx := r.Context()
	as, err := lineup.Assignments(ctx, s.DB, sv.ID)
	if err != nil {
		return adminService{}, err
	}
	starts, _ := sv.StartsAt()
	a := adminService{Service: sv, Detail: notice.Notice{Service: sv, StartsAt: starts}, Assignments: as, Next: next}
	for _, x := range as {
		switch x.State {
		case lineup.Confirmed:
			a.Confirmed++
		case lineup.Assigned:
			a.Unconfirmed++
		case lineup.Open:
			a.Open++
		}
	}
	if a.Evening = sv.Format == "evening"; a.Evening {
		e, err := evening.Get(ctx, s.DB, sv.Occasion)
		switch {
		case err == nil:
			a.Preacher = e.Preacher()
		case !errors.Is(err, evening.ErrNotEntered):
			return a, err
		}
		// EVE-12: a deacon in an evening lineup is there by override.
		a.Deacons, a.Pastors = map[int64]bool{}, map[int64]bool{}
		for _, x := range as {
			o, err := officer.Get(ctx, s.DB, x.OfficerID)
			if err == nil && o.Office == officer.Deacon {
				a.Deacons[x.OfficerID] = true
			}
			if err == nil && o.Office == officer.TE {
				a.Pastors[x.OfficerID] = true
			}
		}
	}
	if err := adminAway(r, s.DB, &a); err != nil {
		return a, err
	}
	return a, adminStandby(r, s.DB, &a)
}

// adminAway names, for each open position in a morning lineup, the man
// the base roster has there if he is unavailable for the service, so the
// administrator sees why it is open (GEN-2).
func adminAway(r *http.Request, d *sql.DB, a *adminService) error {
	if a.Service.Format != "morning" || a.Open == 0 || a.Service.Status == lineup.Cancelled {
		return nil
	}
	away, err := unavail.Who(r.Context(), d, a.Service.Date, a.Service.Slot())
	if err != nil || len(away) == 0 {
		return err
	}
	es, err := roster.List(r.Context(), d, a.Service.DeaconTeam, a.Service.ServiceNo)
	if err != nil {
		return err
	}
	who := map[int64]roster.Entry{}
	for _, e := range es {
		who[e.Position.ID] = e
	}
	a.Away = map[int64]string{}
	for _, x := range a.Assignments {
		if e := who[x.Position.ID]; x.State == lineup.Open && e.OfficerID != 0 && away[e.OfficerID] {
			a.Away[x.ID] = e.Name
		}
	}
	return nil
}

// adminStandby fills in a service's standby list and open offers.
func adminStandby(r *http.Request, d *sql.DB, a *adminService) error {
	var err error
	if a.Standby, err = standby.List(r.Context(), d, a.Service.ID); err != nil {
		return err
	}
	a.StandbyTarget = standby.Target(a.Service.Format)
	os, err := offer.ForService(r.Context(), d, a.Service.ID)
	if err != nil {
		return err
	}
	for _, o := range os {
		if o.Status != offer.StatusOpen {
			continue
		}
		x, err := lineup.GetAssignment(r.Context(), d, o.AssignmentID)
		if err != nil {
			return err
		}
		ao := adminOpening{Code: x.Position.Code, Tier: o.Tier, Note: o.Note}
		if !o.NextAt.IsZero() {
			ao.Next = o.NextAt.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm")
		}
		a.Offers = append(a.Offers, ao)
	}
	return nil
}

func outboxCounts(r *http.Request, d *sql.DB, into map[string]int) error {
	rows, err := d.QueryContext(r.Context(), `SELECT status, count(*) FROM outbox GROUP BY status`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return err
		}
		into[status] = n
	}
	for _, st := range []string{outbox.Queued, outbox.Sending, outbox.Sent, outbox.Failed, outbox.Skipped} {
		if _, ok := into[st]; !ok {
			into[st] = 0
		}
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}
