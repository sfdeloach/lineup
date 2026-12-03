package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/staff"
)

// Roles (ACC-3, OFF-9): administrators are officers or staff; viewers
// are staff only. The last active administrator can't be removed.

type rolesData struct {
	Page
	Admins, Viewers, Packets []access.GrantRow
	CanAdmin                 []Option // active people without the admin role
	CanView                  []Option // active staff without the viewer role
	CanPacket                []Option // active staff without the packet role (NFR-13)
}

// KindName is "officer" or "staff", for reading.
func (rolesData) KindName(p person.Person) string {
	if p.Ref.Kind == person.Officer {
		return "Officer"
	}
	return "Staff"
}

func (s *Server) rolesPage(w http.ResponseWriter, r *http.Request, status int, f *Form, problem string) {
	ctx := r.Context()
	gs, err := access.Grants(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := rolesData{Page: s.page(r, "Roles", "roles")}
	d.Form, d.Problem = f, problem
	has := map[string]bool{}
	for _, g := range gs {
		has[string(g.Role)+" "+g.Holder.Ref.String()] = true
		switch g.Role {
		case access.Admin:
			d.Admins = append(d.Admins, g)
		case access.Viewer:
			d.Viewers = append(d.Viewers, g)
		case access.Packet:
			d.Packets = append(d.Packets, g)
		}
	}
	ss, err := staff.List(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	os, err := officer.List(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.CanAdmin = []Option{{"", "Choose a person"}}
	d.CanView = []Option{{"", "Choose a staff member"}}
	d.CanPacket = []Option{{"", "Choose a staff record"}}
	for _, x := range ss {
		ref := person.StaffRef(x.ID).String()
		if !x.Active {
			continue
		}
		if !has["admin "+ref] {
			d.CanAdmin = append(d.CanAdmin, Option{ref, x.Name + " (staff)"})
		}
		if !has["viewer "+ref] {
			d.CanView = append(d.CanView, Option{ref, x.Name})
		}
		if !has["packet "+ref] {
			d.CanPacket = append(d.CanPacket, Option{ref, x.Name})
		}
	}
	for _, o := range os {
		ref := person.OfficerRef(o.ID).String()
		if o.Active && !has["admin "+ref] {
			d.CanAdmin = append(d.CanAdmin, Option{ref, o.Name + " (" + officeName(o.Office) + ")"})
		}
	}
	s.renderAdmin(w, r, status, "roles", &d)
}

func (s *Server) roles(w http.ResponseWriter, r *http.Request) {
	s.rolesPage(w, r, http.StatusOK, nil, "")
}

// roleForm reads the role and person of a grant or revoke.
func roleForm(w http.ResponseWriter, r *http.Request) (access.Role, person.Ref, *Form, bool) {
	f, err := parseForm(w, r, "role", "person")
	if err != nil {
		return "", person.Ref{}, nil, false
	}
	role := access.Role(f.Get("role"))
	ref, err := person.ParseRef(f.Get("person"))
	if err != nil {
		f.Problems.Add("person", "Choose a person.")
	}
	if !role.Granted() {
		f.Problems.Add("role", "Choose a role.")
	}
	return role, ref, f, true
}

func (s *Server) roleGrant(w http.ResponseWriter, r *http.Request) {
	role, ref, f, ok := roleForm(w, r)
	if !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if len(f.Problems) > 0 {
		// The two grant forms share field names; say which one in the banner.
		s.rolesPage(w, r, http.StatusUnprocessableEntity, nil, "Choose a person to give the role to.")
		return
	}
	err := admin.Grant(r.Context(), s.DB, actor(r), ref, role, s.now())
	switch {
	case errors.Is(err, access.ErrViewerNotStaff):
		s.rolesPage(w, r, http.StatusUnprocessableEntity, nil, "Only staff can be viewers. Officers already see the lineup.")
		return
	case errors.Is(err, access.ErrPacketNotStaff):
		s.rolesPage(w, r, http.StatusUnprocessableEntity, nil, "Only a staff record can receive the fallback packet. Add the mailbox on the Staff page first.")
		return
	case errors.Is(err, person.ErrNotFound):
		s.rolesPage(w, r, http.StatusUnprocessableEntity, nil, "That person wasn't found.")
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/roles", "granted")
}

func (s *Server) roleRevoke(w http.ResponseWriter, r *http.Request) {
	role, ref, f, ok := roleForm(w, r)
	if !ok || len(f.Problems) > 0 {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	err := admin.Revoke(r.Context(), s.DB, actor(r), ref, role, s.now())
	switch {
	case errors.Is(err, access.ErrLastAdmin):
		s.rolesPage(w, r, http.StatusConflict, nil,
			"This is the last active administrator, so the role can't be removed. Make someone else an administrator first.")
		return
	case errors.Is(err, access.ErrNoGrant), errors.Is(err, person.ErrNotFound):
		redirect(w, r, "/admin/roles", "")
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	redirect(w, r, "/admin/roles", "revoked")
}

// Day-of leads (DAY-1): a default man, changeable service by service.

type leadsData struct {
	Page
	Default  leadInfo
	Officers []Option // active officers, by name
	Services []serviceLead
}

type leadInfo struct {
	ID      int64
	Name    string
	Warning string // why he can't be the lead as things stand
}

type serviceLead struct {
	Service lineup.Service
	Own     int64    // its own lead's officer ID, 0 for the default
	Lead    leadInfo // the effective lead
	Choices []Option // "the default", then the active officers
}

// OwnValue is the select's current value.
func (l serviceLead) OwnValue() string {
	if l.Own == 0 {
		return ""
	}
	return strconv.FormatInt(l.Own, 10)
}

// DefaultValue is the default lead select's current value.
func (d leadsData) DefaultValue() string {
	if d.Default.ID == 0 {
		return ""
	}
	return strconv.FormatInt(d.Default.ID, 10)
}

func leadOf(o officer.Officer) leadInfo {
	l := leadInfo{ID: o.ID, Name: o.Name}
	switch {
	case !o.Active:
		l.Warning = o.Name + " is inactive. Choose someone else."
	case o.Mobile == "":
		l.Warning = "He has no mobile number, so a man releasing after the deadline can't be shown a number to call (CRC-7)."
	}
	return l
}

func (s *Server) leadsPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	ctx := r.Context()
	d := leadsData{Page: s.page(r, "Day-of leads", "leads")}
	d.Problem = problem
	os, err := officer.List(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	byID := map[int64]officer.Officer{}
	for _, o := range os {
		byID[o.ID] = o
		if o.Active {
			d.Officers = append(d.Officers, Option{strconv.FormatInt(o.ID, 10), o.Name})
		}
	}
	def, err := dayof.Default(ctx, s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if def != 0 {
		d.Default = leadOf(byID[def])
	}
	ss, err := lineup.UpcomingServices(ctx, s.DB, s.now().In(lineup.Zone).Format(lineup.DateLayout))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	defaultLabel := "The default (none set)"
	if d.Default.Name != "" {
		defaultLabel = "The default (" + d.Default.Name + ")"
	}
	for _, sv := range ss {
		if sv.Status == lineup.Cancelled {
			continue
		}
		own, err := dayof.Own(ctx, s.DB, sv.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		sl := serviceLead{Service: sv, Own: own, Choices: append([]Option{{"", defaultLabel}}, d.Officers...)}
		switch {
		case own != 0:
			sl.Lead = leadOf(byID[own])
		case def != 0:
			sl.Lead = d.Default
		default:
			sl.Lead = leadInfo{Warning: "No day-of lead: choose one, or set the default."}
		}
		d.Services = append(d.Services, sl)
	}
	s.renderAdmin(w, r, status, "leads", &d)
}

func (s *Server) leads(w http.ResponseWriter, r *http.Request) { s.leadsPage(w, r, http.StatusOK, "") }

// leadOfficer reads the chosen officer: 0 for "the default".
func leadOfficer(w http.ResponseWriter, r *http.Request) (int64, bool) {
	f, err := parseForm(w, r, "officer")
	if err != nil {
		return 0, false
	}
	if f.Get("officer") == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(f.Get("officer"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) leadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, admin.ErrInactiveLead):
		s.leadsPage(w, r, http.StatusUnprocessableEntity, "The day-of lead must be an active officer.")
	case errors.Is(err, officer.ErrNotFound):
		s.leadsPage(w, r, http.StatusUnprocessableEntity, "That officer wasn't found.")
	case errors.Is(err, lineup.ErrNotFound):
		s.notFound(w, r, "service")
	default:
		s.serverError(w, r, err)
	}
}

func (s *Server) leadDefault(w http.ResponseWriter, r *http.Request) {
	id, ok := leadOfficer(w, r)
	if !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if id == 0 {
		s.leadsPage(w, r, http.StatusUnprocessableEntity, "Choose an officer to be the default day-of lead.")
		return
	}
	if err := admin.SetDefaultLead(r.Context(), s.DB, actor(r), id, s.now()); err != nil {
		s.leadError(w, r, err)
		return
	}
	redirect(w, r, "/admin/leads", "lead-saved")
}

func (s *Server) leadService(w http.ResponseWriter, r *http.Request) {
	sid, ok := pathID(r, "service")
	if !ok {
		s.notFound(w, r, "service")
		return
	}
	id, ok := leadOfficer(w, r)
	if !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if err := admin.SetServiceLead(r.Context(), s.DB, actor(r), sid, id, s.now()); err != nil {
		s.leadError(w, r, err)
		return
	}
	redirect(w, r, "/admin/leads", "lead-saved")
}

// The audit log (ACC-8): the latest changes, names only.

type auditData struct {
	Page
	Entries []audit.Entry
	Months  int
}

// At is when an entry was made, Eastern.
func (auditData) At(e audit.Entry) string {
	return e.At.In(lineup.Zone).Format("Mon Jan 2, 2006, 3:04 pm")
}

// What names what changed.
func (auditData) What(e audit.Entry) string {
	switch e.Kind {
	case audit.Officer:
		return "Officer " + e.Subject
	case audit.Staff:
		return "Staff " + e.Subject
	case audit.Role:
		return "Role: " + e.Subject
	case audit.DayOfLead:
		return "Day-of lead: " + e.Subject
	case audit.Setting:
		return "Setting " + e.Subject
	case audit.Guide:
		return "Guide: " + e.Subject
	}
	return e.Subject
}

const auditShown = 200

func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	es, err := audit.List(r.Context(), s.DB, auditShown)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := auditData{Page: s.page(r, "Audit log", "audit"), Entries: es}
	if set, err := settings.Load(r.Context(), s.DB); err == nil {
		d.Months = set.AuditMonths
	}
	s.renderAdmin(w, r, http.StatusOK, "audit", &d)
}

// totpResetData is the confirmation page for resetting someone's
// authenticator app (ACC-6).
type totpResetData struct {
	Page
	Who      person.Person
	Enrolled bool
	Self     bool
}

// totpPerson reads the {person} path value: an administrator.
func (s *Server) totpPerson(w http.ResponseWriter, r *http.Request) (person.Person, bool) {
	ref, err := person.ParseRef(r.PathValue("person"))
	if err != nil {
		s.notFound(w, r, "person")
		return person.Person{}, false
	}
	p, err := person.Lookup(r.Context(), s.DB, ref)
	if errors.Is(err, person.ErrNotFound) {
		s.notFound(w, r, "person")
		return person.Person{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return person.Person{}, false
	}
	return p, true
}

func (s *Server) totpResetPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.totpPerson(w, r)
	if !ok {
		return
	}
	enrolled, err := auth.Enrolled(r.Context(), s.DB, p.Ref)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderAdmin(w, r, http.StatusOK, "totp-reset", &totpResetData{Page: s.page(r, "Reset authenticator app", "roles"),
		Who: p, Enrolled: enrolled, Self: user(r).Person.Ref == p.Ref})
}

func (s *Server) totpReset(w http.ResponseWriter, r *http.Request) {
	p, ok := s.totpPerson(w, r)
	if !ok {
		return
	}
	if _, err := admin.ResetTOTP(r.Context(), s.DB, actor(r), p.Ref, s.now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	if user(r).Person.Ref == p.Ref { // he reset his own: he is signed out
		s.clearSessionCookie(w)
		redirect(w, r, "/signin", "signed-out")
		return
	}
	redirect(w, r, "/admin/roles", "totp-reset")
}
