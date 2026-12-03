package web

import (
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Standing unavailability (OFF-7, OFF-8, GEN-2): entered by the
// administrator for active REs and deacons. Adding one that would change
// something a man has been told of shows what will happen first.

var unavailFields = []string{"officer", "from", "to", "services", "first", "second", "evening"}

type unavailListData struct {
	Page
	Entries  []unavail.Entry
	Officers []Option // for the filter; the first is everyone
	Show     string   // the officer filtered on, "" for everyone
	AddHref  string
}

type unavailData struct {
	Page
	Officers []Option
}

// unavailOfficers lists who may be marked unavailable: active REs and
// deacons, by name.
func (s *Server) unavailOfficers(r *http.Request) ([]Option, error) {
	all, err := officer.List(r.Context(), s.DB)
	if err != nil {
		return nil, err
	}
	var out []Option
	for _, o := range all {
		if o.Active && (o.Office == officer.RE || o.Office == officer.Deacon) {
			out = append(out, Option{strconv.FormatInt(o.ID, 10), o.Name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out, nil
}

func (s *Server) today() string { return s.now().In(lineup.Zone).Format(lineup.DateLayout) }

func (s *Server) unavailList(w http.ResponseWriter, r *http.Request) {
	d := unavailListData{Page: s.page(r, "Unavailability", "unavailability"), AddHref: "/admin/unavailability/new"}
	var id int64
	if v := r.URL.Query().Get("officer"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			id, d.Show = n, v
			d.AddHref += "?officer=" + v
		}
	}
	var err error
	if d.Entries, err = unavail.List(r.Context(), s.DB, id, s.today()); err != nil {
		s.serverError(w, r, err)
		return
	}
	os, err := s.unavailOfficers(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Officers = append([]Option{{"", "Everyone"}}, os...)
	s.renderAdmin(w, r, http.StatusOK, "unavailability", &d)
}

func (s *Server) unavailNew(w http.ResponseWriter, r *http.Request) {
	f := newForm(unavailFields...)
	f.Values["officer"] = r.URL.Query().Get("officer")
	s.unavailForm(w, r, http.StatusOK, f)
}

func (s *Server) unavailForm(w http.ResponseWriter, r *http.Request, status int, f *Form) {
	os, err := s.unavailOfficers(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := unavailData{Page: s.page(r, "Add unavailability", "unavailability"),
		Officers: append([]Option{{"", "Choose an officer"}}, os...)}
	d.Form = f
	s.renderAdmin(w, r, status, "unavailable", &d)
}

type unavailConfirmData struct {
	Page
	Preview flow.Unavailability
	Hidden  []Option
}

// Offered and Late split the published positions by how they're filled.
func (d unavailConfirmData) Offered() []flow.Released {
	return byHow(d.Preview.Published(), flow.HowOffered)
}
func (d unavailConfirmData) Late() []flow.Released   { return byHow(d.Preview.Published(), flow.HowLate) }
func (d unavailConfirmData) Drafts() []flow.Released { return byHow(d.Preview.Released, flow.HowOpen) }

func byHow(rs []flow.Released, how string) []flow.Released {
	var out []flow.Released
	for _, r := range rs {
		if r.How == how {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) unavailCreate(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, unavailFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	id, _ := strconv.ParseInt(f.Get("officer"), 10, 64)
	e := unavail.Entry{OfficerID: id, From: f.Get("from"), To: f.Get("to"),
		First: f.Get("first") == "1", Second: f.Get("second") == "1", Evening: f.Get("evening") == "1"}
	_, err = admin.AddUnavailability(r.Context(), s.DB, actor(r), e, r.PostFormValue("confirm") == "1", s.now())
	var nc *admin.UnavailableNeedsConfirm
	switch {
	case f.Refuse(err):
		s.unavailForm(w, r, http.StatusUnprocessableEntity, f)
	case errors.As(err, &nc):
		d := &unavailConfirmData{Page: s.page(r, "Confirm the unavailability", "unavailability"), Preview: nc.Preview}
		for _, k := range f.Order {
			d.Hidden = append(d.Hidden, Option{k, f.Get(k)})
		}
		s.renderAdmin(w, r, http.StatusOK, "unavailable-confirm", d)
	case err != nil:
		s.serverError(w, r, err)
	default:
		redirect(w, r, "/admin/unavailability?officer="+strconv.FormatInt(id, 10), "unavail-added")
	}
}

// officerPath is where a Remove button on the officer's page returns to.
var officerPath = regexp.MustCompile(`^/admin/officers/[0-9]+$`)

func (s *Server) unavailRemove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "unavailability")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err := admin.RemoveUnavailability(r.Context(), s.DB, actor(r), id, s.now())
	if errors.Is(err, unavail.ErrNotFound) {
		s.notFound(w, r, "unavailability")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	back := "/admin/unavailability"
	if b := r.PostFormValue("back"); officerPath.MatchString(b) {
		back = b
	}
	redirect(w, r, back, "unavail-removed")
}
