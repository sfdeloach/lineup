package web

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/packet"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Officers (OFF-1, OFF-3, OFF-10). Administrators see email and mobile
// here (ACC-7); no officer or viewer page shows them.

var officerFields = []string{"name", "office", "team", "email", "mobile"}

// officerFilters are the officer list's views.
var officerFilters = []struct{ Key, Label string }{
	{"", "Active"}, {"TE", "Pastors"}, {"RE", "Elders"}, {"DEACON", "Deacons"}, {"inactive", "Inactive"}, {"all", "Everyone"},
}

type officerListData struct {
	Page
	Officers []officer.Officer
	Show     string
	Filters  []filterLink
}

type filterLink struct {
	Href, Label string
	Current     bool
}

func (s *Server) officerList(w http.ResponseWriter, r *http.Request) {
	all, err := officer.List(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := officerListData{Page: s.page(r, "Officers", "officers"), Show: r.URL.Query().Get("show")}
	for _, f := range officerFilters {
		href := "/admin/officers"
		if f.Key != "" {
			href += "?show=" + f.Key
		}
		d.Filters = append(d.Filters, filterLink{href, f.Label, f.Key == d.Show})
	}
	for _, o := range all {
		switch d.Show {
		case "all":
		case "inactive":
			if o.Active {
				continue
			}
		case "TE", "RE", "DEACON":
			if !o.Active || string(o.Office) != d.Show {
				continue
			}
		default:
			if !o.Active {
				continue
			}
		}
		d.Officers = append(d.Officers, o)
	}
	s.renderAdmin(w, r, http.StatusOK, "officers", &d)
}

// OfficeName is how an office reads on screen.
func (officerListData) OfficeName(o officer.Office) string { return officeName(o) }

func officeName(o officer.Office) string { return o.Name() }

type officerData struct {
	Page
	Officer officer.Officer // as stored; zero for a new one
	New     bool
	Roles   []access.Role
	// His current and upcoming unavailability (OFF-7), for an active RE
	// or deacon.
	Unavailable    []unavail.Entry
	MayBeAvailable bool
}

// OfficeName is how an office reads on screen.
func (officerData) OfficeName(o officer.Office) string { return officeName(o) }

func officerForm(o officer.Officer) *Form {
	f := newForm(officerFields...)
	f.Values["name"], f.Values["office"], f.Values["team"] = o.Name, string(o.Office), o.Team
	f.Values["email"], f.Values["mobile"] = o.Email, displayMobile(o.Mobile)
	return f
}

// fromForm reads an officer from a form. A team is kept for deacons
// only, so changing a deacon's office doesn't trip over his old team.
func fromForm(f *Form) officer.Officer {
	o := officer.Officer{Name: f.Get("name"), Office: officer.Office(f.Get("office")),
		Email: f.Get("email"), Mobile: f.Get("mobile")}
	if o.Office == officer.Deacon {
		o.Team = f.Get("team")
	}
	return o
}

func (s *Server) officerNew(w http.ResponseWriter, r *http.Request) {
	d := officerData{Page: s.page(r, "Add an officer", "officers"), New: true}
	d.Form = newForm(officerFields...)
	s.renderAdmin(w, r, http.StatusOK, "officer", &d)
}

func (s *Server) officerCreate(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, officerFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err = admin.CreateOfficer(r.Context(), s.DB, actor(r), fromForm(f), s.now())
	if f.Refuse(err) {
		d := officerData{Page: s.page(r, "Add an officer", "officers"), New: true}
		d.Form = f
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "officer", &d)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/officers", "officer-added")
}

// loadOfficer reads the {id} officer, answering 404 if there is none.
func (s *Server) loadOfficer(w http.ResponseWriter, r *http.Request) (officer.Officer, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "officer")
		return officer.Officer{}, false
	}
	o, err := officer.Get(r.Context(), s.DB, id)
	if errors.Is(err, officer.ErrNotFound) {
		s.notFound(w, r, "officer")
		return o, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return o, false
	}
	return o, true
}

func (s *Server) officerPage(w http.ResponseWriter, r *http.Request, status int, o officer.Officer, f *Form, problem string) {
	d := officerData{Page: s.page(r, o.Name, "officers"), Officer: o}
	d.Form, d.Problem = f, problem
	if o.Active {
		roles, err := access.Roles(r.Context(), s.DB, person.OfficerRef(o.ID))
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, x := range roles {
			if x.Granted() {
				d.Roles = append(d.Roles, x)
			}
		}
		if o.Office == officer.RE || o.Office == officer.Deacon {
			d.MayBeAvailable = true
			if d.Unavailable, err = unavail.List(r.Context(), s.DB, o.ID, s.today()); err != nil {
				s.serverError(w, r, err)
				return
			}
		}
	}
	s.renderAdmin(w, r, status, "officer", &d)
}

func (s *Server) officerEdit(w http.ResponseWriter, r *http.Request) {
	if o, ok := s.loadOfficer(w, r); ok {
		s.officerPage(w, r, http.StatusOK, o, officerForm(o), "")
	}
}

func (s *Server) officerUpdate(w http.ResponseWriter, r *http.Request) {
	o, ok := s.loadOfficer(w, r)
	if !ok {
		return
	}
	f, err := parseForm(w, r, officerFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	edit := fromForm(f)
	edit.ID = o.ID
	_, err = admin.UpdateOfficer(r.Context(), s.DB, actor(r), edit, s.now())
	if f.Refuse(err) {
		s.officerPage(w, r, http.StatusUnprocessableEntity, o, f, "")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/officers", "officer-saved")
}

type deactivateData struct {
	Page
	D flow.Deactivation
}

// HowText says how a released position will be filled.
func (deactivateData) HowText(how string) string {
	switch how {
	case flow.HowOffered:
		return "offered to others in the usual order"
	case flow.HowLate:
		return "after the deadline: you and the day-of lead are emailed, to fill it by hand"
	case flow.HowNextRE:
		return "he is no longer among the pastors serving, so the next elder in the rotation is added and emailed"
	}
	return "left open; it is offered when the lineup is published"
}

// officerDeactivatePage says what deactivating him will do (OFF-3).
// Opening it changes nothing.
func (s *Server) officerDeactivatePage(w http.ResponseWriter, r *http.Request) {
	o, ok := s.loadOfficer(w, r)
	if !ok {
		return
	}
	if !o.Active {
		redirect(w, r, fmt.Sprintf("/admin/officers/%d", o.ID), "")
		return
	}
	s.deactivatePage(w, r, http.StatusOK, o, "")
}

func (s *Server) deactivatePage(w http.ResponseWriter, r *http.Request, status int, o officer.Officer, problem string) {
	dz, err := flow.PreviewDeactivation(r.Context(), s.DB, o.ID, s.now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := deactivateData{Page: s.page(r, "Deactivate "+o.Name, "officers"), D: dz}
	d.Problem = problem
	s.renderAdmin(w, r, status, "deactivate", &d)
}

func (s *Server) officerDeactivate(w http.ResponseWriter, r *http.Request) {
	o, ok := s.loadOfficer(w, r)
	if !ok {
		return
	}
	_, err := admin.DeactivateOfficer(r.Context(), s.DB, actor(r), o.ID, s.now())
	switch {
	case errors.Is(err, access.ErrLastAdmin):
		s.deactivatePage(w, r, http.StatusConflict, o,
			o.Name+" is the last active administrator. Make someone else an administrator first, on the Roles page.")
		return
	case errors.Is(err, flow.ErrAlreadyInactive):
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/admin/officers/%d", o.ID), "officer-deactivated")
}

func (s *Server) officerReactivate(w http.ResponseWriter, r *http.Request) {
	o, ok := s.loadOfficer(w, r)
	if !ok {
		return
	}
	err := admin.ReactivateOfficer(r.Context(), s.DB, actor(r), o.ID, s.now())
	if errors.Is(err, officer.ErrNoEmail) { // REC-3
		s.officerPage(w, r, http.StatusConflict, o, officerForm(o),
			"Enter and save a new email address for "+o.Name+" first: his old contact details were deleted after he left.")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/admin/officers/%d", o.ID), "officer-reactivated")
}

// officerResumeEmail lets email go to an officer again after a bounce
// or complaint stopped it (NOT-9).
func (s *Server) officerResumeEmail(w http.ResponseWriter, r *http.Request) {
	o, ok := s.loadOfficer(w, r)
	if !ok {
		return
	}
	if err := admin.ResumeOfficerEmail(r.Context(), s.DB, actor(r), o.ID, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/admin/officers/%d", o.ID), "email-resumed")
}

// officerCSV exports every officer to a spreadsheet (OFF-10). It holds
// contact details, so it is for administrators only, like this page.
func (s *Server) officerCSV(w http.ResponseWriter, r *http.Request) {
	os, err := officer.List(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="officers.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"Name", "Office", "Team", "Active", "Email", "Mobile"})
	for _, o := range os {
		active := "yes"
		if !o.Active {
			active = "no"
		}
		row := []string{o.Name, string(o.Office), o.Team, active, o.Email, displayMobile(o.Mobile)}
		for i := range row {
			row[i] = safeCell(row[i])
		}
		cw.Write(row)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		s.log().Error("officer export", "err", err)
	}
}

// safeCell stops a spreadsheet reading a cell as a formula: one that
// starts with = + - @ or a tab or return gets a leading apostrophe.
// Mobiles are written as "(407) 555-0101", so they never need it.
func safeCell(v string) string { return packet.SafeCell(v) }

// Staff (OFF-1, OFF-9): name and email only.

var staffFields = []string{"name", "email"}

type staffListData struct {
	Page
	Staff []staffRow
}

type staffRow struct {
	staff.Staff
	Roles []access.Role
}

func (s *Server) staffList(w http.ResponseWriter, r *http.Request) {
	ss, err := staff.List(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := staffListData{Page: s.page(r, "Staff", "staff")}
	for _, x := range ss {
		roles, err := access.Roles(r.Context(), s.DB, person.StaffRef(x.ID))
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Staff = append(d.Staff, staffRow{x, roles})
	}
	s.renderAdmin(w, r, http.StatusOK, "staff-list", &d)
}

type staffData struct {
	Page
	Staff staff.Staff
	New   bool
	Roles []access.Role
}

func (s *Server) staffNew(w http.ResponseWriter, r *http.Request) {
	d := staffData{Page: s.page(r, "Add a staff member", "staff"), New: true}
	d.Form = newForm(staffFields...)
	s.renderAdmin(w, r, http.StatusOK, "staff", &d)
}

func (s *Server) staffCreate(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, staffFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err = admin.CreateStaff(r.Context(), s.DB, actor(r), staff.Staff{Name: f.Get("name"), Email: f.Get("email")}, s.now())
	if f.Refuse(err) {
		d := staffData{Page: s.page(r, "Add a staff member", "staff"), New: true}
		d.Form = f
		s.renderAdmin(w, r, http.StatusUnprocessableEntity, "staff", &d)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/staff", "staff-added")
}

func (s *Server) loadStaff(w http.ResponseWriter, r *http.Request) (staff.Staff, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		s.notFound(w, r, "staff member")
		return staff.Staff{}, false
	}
	x, err := staff.Get(r.Context(), s.DB, id)
	if errors.Is(err, staff.ErrNotFound) {
		s.notFound(w, r, "staff member")
		return x, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return x, false
	}
	return x, true
}

func (s *Server) staffPage(w http.ResponseWriter, r *http.Request, status int, x staff.Staff, f *Form, problem string) {
	d := staffData{Page: s.page(r, x.Name, "staff"), Staff: x}
	d.Form, d.Problem = f, problem
	roles, err := access.Roles(r.Context(), s.DB, person.StaffRef(x.ID))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.Roles = roles
	s.renderAdmin(w, r, status, "staff", &d)
}

func staffForm(x staff.Staff) *Form {
	f := newForm(staffFields...)
	f.Values["name"], f.Values["email"] = x.Name, x.Email
	return f
}

func (s *Server) staffEdit(w http.ResponseWriter, r *http.Request) {
	if x, ok := s.loadStaff(w, r); ok {
		s.staffPage(w, r, http.StatusOK, x, staffForm(x), "")
	}
}

func (s *Server) staffUpdate(w http.ResponseWriter, r *http.Request) {
	x, ok := s.loadStaff(w, r)
	if !ok {
		return
	}
	f, err := parseForm(w, r, staffFields...)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	_, err = admin.UpdateStaff(r.Context(), s.DB, actor(r), staff.Staff{ID: x.ID, Name: f.Get("name"), Email: f.Get("email")}, s.now())
	if f.Refuse(err) {
		s.staffPage(w, r, http.StatusUnprocessableEntity, x, f, "")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/staff", "staff-saved")
}

// staffSetActive deactivates or reactivates a staff member. Nothing else
// hangs on staff, so it needs no confirmation page; it is undone by
// reactivating.
func (s *Server) staffSetActive(active bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		x, ok := s.loadStaff(w, r)
		if !ok {
			return
		}
		err := admin.SetStaffActive(r.Context(), s.DB, actor(r), x.ID, active, s.now())
		if errors.Is(err, access.ErrLastAdmin) {
			s.staffPage(w, r, http.StatusConflict, x, staffForm(x),
				x.Name+" is the last active administrator. Make someone else an administrator first, on the Roles page.")
			return
		}
		if errors.Is(err, officer.ErrNoEmail) { // REC-3
			s.staffPage(w, r, http.StatusConflict, x, staffForm(x),
				"Enter and save a new email address for "+x.Name+" first: the old contact details were deleted after they left.")
			return
		}
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		key := "staff-deactivated"
		if active {
			key = "staff-reactivated"
		}
		redirect(w, r, fmt.Sprintf("/admin/staff/%d", x.ID), key)
	}
}

// staffResumeEmail lets email go to a staff member again after a bounce
// or complaint stopped it (NOT-9).
func (s *Server) staffResumeEmail(w http.ResponseWriter, r *http.Request) {
	x, ok := s.loadStaff(w, r)
	if !ok {
		return
	}
	if err := admin.ResumeStaffEmail(r.Context(), s.DB, actor(r), x.ID, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/admin/staff/%d", x.ID), "email-resumed")
}
