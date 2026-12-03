package web

import (
	"database/sql"
	"net/http"
	"slices"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dayof"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/person"
)

// meData is a signed-in person's own page: his upcoming positions
// (CRC-11), his own contact details (ACC-10) and signing out (ACC-9).
// It shows nobody else's email or phone (ACC-7).
type meData struct {
	Page
	Officer  bool
	Held     []lineup.Held
	Email    string
	Mobile   string // E.164, officers only
	Admin    bool
	MFA      bool // passed the app step in this session
	Enrolled bool
	Left     int       // recovery codes left
	Leads    []dayLink // services he is day-of lead for (DAY-2)
	Viewing  []dayLink // a viewer's day-of views open now
}

// dayLink is a service on My page with its day-of view, open or not yet.
type dayLink struct {
	Service lineup.Service
	Open    bool
	Opens   time.Time
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := user(r)
	d := &meData{Page: s.page(r, "My page", "me"), Email: u.Person.Email, Mobile: u.Person.Mobile,
		Admin: u.Admin(), MFA: u.Session.MFA}
	if u.Person.Ref.Kind == person.Officer {
		d.Officer = true
		// A deacon holds an evening position only when placed in it,
		// which is when access.SeesService lets him see it (ACC-2, EVE-12).
		held, err := lineup.HeldBy(ctx, s.DB, u.Person.Ref.ID, s.now())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Held = held
		ss, err := s.leadServices(ctx, u.Person.Ref)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if d.Leads, err = s.dayLinks(r, ss, false); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	if slices.Contains(u.Roles, access.Viewer) {
		ss, err := lineup.UpcomingServices(ctx, s.DB, s.now().In(lineup.Zone).Format(lineup.DateLayout))
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if d.Viewing, err = s.dayLinks(r, ss, true); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	if d.Admin {
		var err error
		if d.Enrolled, err = auth.Enrolled(ctx, s.DB, u.Person.Ref); err != nil {
			s.serverError(w, r, err)
			return
		}
		if d.Left, err = auth.RecoveryLeft(ctx, s.DB, u.Person.Ref); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	s.renderAdmin(w, r, http.StatusOK, "me", d)
}

// meCodes makes a new set of recovery codes, replacing the old. Only
// after the app step in this session, so a stolen email alone can't.
func (s *Server) meCodes(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	enrolled, err := auth.Enrolled(r.Context(), s.DB, u.Person.Ref)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !u.Admin() || !u.Session.MFA || !enrolled {
		s.forbidden(w, r, "Enter your code first",
			"To make new recovery codes, sign in with your authenticator app code in this session.")
		return
	}
	var codes []string
	err = inTx(r, s.DB, func(tx *sql.Tx) error {
		var err error
		codes, err = auth.NewRecoveryCodes(r.Context(), tx, u.Person.Ref, s.now())
		return err
	})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "signin-codes", &codesData{Page: s.page(r, "Your new recovery codes", ""),
		Codes: codes, Next: "/me"})
}

// dayLinks gives each published service its day-of view's state; with
// openOnly, only the views open now.
func (s *Server) dayLinks(r *http.Request, ss []lineup.Service, openOnly bool) ([]dayLink, error) {
	var out []dayLink
	for _, sv := range ss {
		if sv.Status != lineup.Published {
			continue
		}
		phase, opens, err := dayof.Window(r.Context(), s.DB, sv, s.now())
		if err != nil {
			return nil, err
		}
		open := phase == dayof.Open || phase == dayof.Day
		if phase == dayof.Closed || (openOnly && !open) {
			continue
		}
		out = append(out, dayLink{Service: sv, Open: open, Opens: opens})
	}
	return out, nil
}
