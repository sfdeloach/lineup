package web

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/roster"
)

// guideData is a position guide page.
type guideData struct {
	Title    string
	Position roster.Position
	Detail   *notice.Notice
}

// guide shows a position's guide. The written guides (GEN-9) aren't
// built yet; for now it shows the position and its trays.
func (s *Server) guide(w http.ResponseWriter, r *http.Request) {
	p, err := roster.PositionByCode(r.Context(), s.DB, r.PathValue("code"))
	if err != nil {
		s.message(w, http.StatusNotFound, messageData{Heading: "No such position",
			Body: "There is no position with that number.", Tone: "warn"})
		return
	}
	n := &notice.Notice{Position: p}
	s.render(w, http.StatusOK, "guide", guideData{Title: "Position guide: " + n.PositionName(), Position: p, Detail: n})
}

// adminService is one service on the administrator page.
type adminService struct {
	Service     lineup.Service
	Detail      notice.Notice
	Assignments []lineup.Assignment
	Confirmed   int
	Unconfirmed int
	Open        int
}

type adminData struct {
	Title    string
	Services []adminService
	Outbox   map[string]int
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
	d := adminData{Title: "Lineups", Outbox: map[string]int{}}
	for _, sv := range ss {
		as, err := lineup.Assignments(ctx, s.DB, sv.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		starts, _ := sv.StartsAt()
		a := adminService{Service: sv, Detail: notice.Notice{Service: sv, StartsAt: starts}, Assignments: as}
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
		d.Services = append(d.Services, a)
	}
	if err := outboxCounts(r, s.DB, d.Outbox); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, http.StatusOK, "admin", d)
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
