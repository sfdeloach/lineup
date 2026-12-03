package web

import (
	"net/http"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
)

// The printable final lineup (DAY-4): every service on a date, each on
// its own sheet, with positions, names, status, trays, the standby list
// and the day-of lead. Names only (ACC-7): the paper may be left lying
// about, so it carries no email or phone number.

type printData struct {
	Page
	Date    string // e.g. "Sunday, January 3, 2027"
	AsOf    string // when it was printed, Eastern
	Lineups []notice.Lineup
}

// State is how settled a lineup is, in words.
func (printData) State(l notice.Lineup) string {
	switch {
	case l.Service.Status == lineup.Draft:
		return "Draft: not yet published"
	case l.Service.Frozen():
		return "Final: frozen at the deadline"
	default:
		return "Published: not final until the deadline"
	}
}

func (s *Server) printDate(w http.ResponseWriter, r *http.Request) {
	date := r.PathValue("date")
	day, err := lineup.ParseDate(date)
	if err != nil {
		s.notFound(w, r, "date")
		return
	}
	ss, err := lineup.Services(r.Context(), s.DB, date)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	dateName := day.Format("Monday, January 2, 2006")
	d := &printData{Page: s.page(r, "Final lineup: "+dateName, "lineups"), Date: dateName,
		AsOf: s.now().In(lineup.Zone).Format("Mon Jan 2, 2006, 3:04 pm")}
	for _, sv := range ss {
		if sv.Status == lineup.Cancelled {
			continue
		}
		l, err := notice.DayLineup(r.Context(), s.DB, sv)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Lineups = append(d.Lineups, l)
	}
	if len(d.Lineups) == 0 {
		s.notFound(w, r, "lineup on that date")
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "print", d)
}
