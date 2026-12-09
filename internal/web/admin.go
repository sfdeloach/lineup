package web

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/guide"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
)

// The admin screens follow the conventions in docs/ADMIN-UI.md:
//
//   - GET shows a page and never changes anything (ACC-5).
//   - POST parses the form, has the admin package validate and make the
//     change with its audit entry, then redirects (303) to a page that
//     says what was done (?done=key). A refused form is shown again with
//     status 422, the values kept, and each problem by its field.
//   - Every admin route goes through adminOnly (session.go): a
//     cross-origin check on POSTs, a signed-in administrator who has
//     passed the authenticator-app step, the form token (CSRF) on a
//     POST, and the signed-in person as the actor.

// adminPages are the admin templates: each page with the layout and the
// shared admin parts (nav, form fields, error summary).
var adminPages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"admin", "officers", "officer", "deactivate", "staff-list", "staff", "roles", "leads", "audit",
		"rosters", "homes", "calendar", "occasion", "ligonier", "calendar-confirm",
		"unavailability", "unavailable", "unavailable-confirm", "evening-list", "evening", "evening-confirm", "rotation",
		"service", "position", "override-confirm", "settings", "alerts", "guides", "guide-edit", "print", "totp-reset"} {
		m[name] = template.Must(template.New("").Funcs(adminFuncs).ParseFS(templateFS,
			"templates/layout.html", "templates/admin-parts.html", "templates/"+name+".html"))
	}
	// Sign-in and a person's own pages use the same parts with their own
	// nav (account-parts.html).
	for _, name := range accountPages {
		m[name] = template.Must(template.New("").Funcs(adminFuncs).ParseFS(templateFS,
			"templates/layout.html", "templates/admin-parts.html", "templates/account-parts.html", "templates/"+name+".html"))
	}
	return m
}()

// accountPages are the sign-in pages and a signed-in person's own pages.
var accountPages = []string{"signin", "signin-sent", "signin-link", "signin-code", "signin-recovery",
	"signin-enrol", "signin-codes", "me", "account-message", "day", "day-choose", "day-confirm",
	"lineups", "lineup", "lineup-claim", "lineup-filled"}

// adminRoute registers an admin handler behind adminOnly, and notes
// its pattern for the ACC-1 route table test.
func (s *Server) adminRoute(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	s.routes = append(s.routes, route{pattern, routeAdmin})
	mux.Handle(pattern, s.adminOnly(h))
}

type actorKey struct{}

// actor is who is making a change from the admin screens: the signed-in
// administrator (ACC-8).
func actor(r *http.Request) admin.Actor {
	if a, ok := r.Context().Value(actorKey{}).(admin.Actor); ok {
		return a
	}
	if u := user(r); u != nil {
		return admin.Actor{By: u.Person.Ref.String()}
	}
	return admin.Actor{By: admin.UI}
}

// Page is what every admin page has.
type Page struct {
	Title   string
	Section string // the nav entry to mark current
	Done    string // what the last change did, from ?done=
	Problem string // why the last change was refused, for the banner
	Form    *Form  // the page's form, if it has one with problems

	// Set from the request by renderAdmin, never by a handler.
	User *signedInUser // who is signed in, or nil
	CSRF string        // the session's form token, for the "csrf" template
}

// HasProblems reports whether the page shows a refused form.
func (p Page) HasProblems() bool {
	return p.Problem != "" || (p.Form != nil && len(p.Form.Problems) > 0)
}

// done messages, by key: fixed text, so nothing a person typed travels
// in a URL.
var done = map[string]string{
	"officer-added":       "Officer added.",
	"officer-saved":       "Changes saved.",
	"officer-deactivated": "Officer deactivated. The administrator alert lists what was done.",
	"officer-reactivated": "Officer reactivated. He holds no positions until he is placed again.",
	"email-resumed":       "Email resumed. If it bounces again, it will stop again.",
	"staff-added":         "Staff member added.",
	"staff-saved":         "Changes saved.",
	"staff-deactivated":   "Staff member deactivated. They no longer hold any role.",
	"staff-reactivated":   "Staff member reactivated.",
	"granted":             "Role granted.",
	"revoked":             "Role revoked.",
	"lead-saved":          "Day-of lead saved.",
	"roster-saved":        "Base roster saved. Lineups generated from now on follow it.",
	"homes-saved":         "Home positions saved. Lineups generated from now on follow them.",
	"drafts-rebuilt":      "Draft lineups rebuilt from the rosters.",
	"occasion-saved":      "Calendar changed. Its lineups follow.",
	"occasion-reset":      "Back on the rule. Its lineups follow.",
	"occasion-added":      "Service added.",
	"occasion-removed":    "Service removed.",
	"ligonier-saved":      "Ligonier Sunday saved.",
	"unavail-added":       "Unavailability added. His positions in the services it covers are open, and he is told of any he had been sent.",
	"unavail-removed":     "Unavailability removed. He is back in draft lineups where his place was still open. Published lineups are unchanged: place him by hand from a lineup's page if wanted.",
	"evening-saved":       "Preacher and pastors saved. Any draft lineup has its elders picked again.",
	"evening-changed":     "Preacher and pastors saved. The lineup below is changed, and the men affected are being emailed.",
	"deacon-placed":       "Deacon placed. He is being emailed his position, guide, and confirm and release links.",
	"evening-published":   "Preacher and pastors saved. The held lineup is now published, and the elders picked have been sent their positions.",
	"rotation-saved":      "Rotation order saved. Draft evening lineups have their elders picked again.",
	"placed":              "Placed. In a published lineup he is being emailed his position to confirm.",
	"replaced":            "Replaced. In a published lineup both men are being emailed.",
	"removed":             "Removed. In a published lineup he is being emailed, and the position is offered or left for you to fill.",
	"confirmed-for":       "Marked confirmed.",
	"moved":               "Moved from standby. He is being emailed his position to confirm.",
	"settings-saved":      "Settings saved. They take effect now.",
	"settings-unchanged":  "Nothing was changed.",
	"paused":              "Messages paused. They are held in the outbox until you resume.",
	"resumed":             "Messages resumed. Held messages are being sent, except any that no longer apply.",
	"alert-seen":          "Alert marked seen.",
	"alerts-seen":         "Alerts marked seen.",
	"guide-saved":         "Guide saved. Anyone opening the guide now sees it.",
	"guide-reset":         "Guide reset to Lineup's text.",
	"checked-in":          "Checked in.",
	"check-cleared":       "Check-in mark cleared.",
	"day-changed":         "Changed. The men affected are being emailed.",
	"day-changed-today":   "Changed. Nobody is emailed today: tell the men in person.",
	"claimed":             "Thank you, the position is yours, and you're confirmed. An email with your guide and a link to release it, if you must, is on its way.",
	"standby-joined":      "Thank you, you're on standby. If a position opens, you'll be among the first offered it, by email. A confirmation with a link to withdraw is on its way.",
	"standby-withdrawn":   "You've withdrawn from standby for this service.",
	"signed-out":          "You're signed out.",
	"signed-out-all":      "You're signed out on every device.",
	"totp-reset":          "Their authenticator app is reset, and they are signed out everywhere. They set up the app again when they next sign in.",
}

func (s *Server) page(r *http.Request, title, section string) Page {
	return Page{Title: title, Section: section, Done: done[r.URL.Query().Get("done")]}
}

// pager is a pointer to an admin page's data, which embeds Page.
type pager interface{ page() *Page }

func (p *Page) page() *Page { return p }

// renderAdmin writes an admin page. A page showing problems gets
// "Error: " in its title, so a screen reader hears it first.
func (s *Server) renderAdmin(w http.ResponseWriter, r *http.Request, status int, name string, data pager) {
	p := data.page()
	if u := user(r); u != nil {
		p.User, p.CSRF = u, auth.CSRF(u.Raw)
	}
	if p.HasProblems() && !strings.HasPrefix(p.Title, "Error: ") {
		p.Title = "Error: " + p.Title
	}
	var b bytes.Buffer
	if err := adminPages[name].ExecuteTemplate(&b, "layout", data); err != nil {
		s.log().Error("render", "page", name, "err", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// redirect answers a successful POST (303 See Other), so reloading the
// page that follows doesn't repeat the change.
func redirect(w http.ResponseWriter, r *http.Request, path, doneKey string) {
	if doneKey != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + "done=" + doneKey
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// maxForm bounds a form's size.
const maxForm = 64 << 10

// Form is a submitted (or prefilled) form: its values and, once refused,
// its problems by field, listed in the page's field order.
type Form struct {
	Values   map[string]string
	Problems check.Problems
	Order    []string // field names in page order, for the error summary
}

func newForm(order ...string) *Form {
	return &Form{Values: map[string]string{}, Problems: check.Problems{}, Order: order}
}

// parseForm reads a POSTed form's fields.
func parseForm(w http.ResponseWriter, r *http.Request, order ...string) (*Form, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	f := newForm(order...)
	for _, k := range order {
		f.Values[k] = strings.TrimSpace(r.PostForm.Get(k))
	}
	return f, nil
}

// Get is a field's value.
func (f *Form) Get(name string) string { return f.Values[name] }

// Refuse takes the problems from an error, reporting whether it held any.
func (f *Form) Refuse(err error) bool {
	ce, ok := asCheck(err)
	if !ok {
		return false
	}
	for k, v := range ce.Problems {
		f.Problems.Add(k, v)
	}
	return true
}

// Problem is one entry in the error summary.
type Problem struct{ Field, Msg string }

// List is the problems in page order.
func (f *Form) List() []Problem {
	var out []Problem
	seen := map[string]bool{}
	for _, k := range f.Order {
		if msg, ok := f.Problems[k]; ok {
			out = append(out, Problem{k, msg})
			seen[k] = true
		}
	}
	for k, msg := range f.Problems {
		if !seen[k] {
			out = append(out, Problem{k, msg})
		}
	}
	return out
}

// pathID reads a numeric path value, such as {id}.
func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, what string) {
	s.renderAdmin(w, r, http.StatusNotFound, "admin", &adminData{Page: Page{Title: "Not found"}, Missing: what})
}

// Field is one form control, for the "input", "radios" and "select"
// templates in admin-parts.html (NFR-2: a visible label, its hint and
// error tied to it with aria-describedby).
type Field struct {
	Name, Label, Type, Value, Error, Hint, Autocomplete string
	Inputmode                                           string // such as "numeric", for a phone's keyboard
	Key                                                 string // the id, when not the name
	Required                                            bool
	Options                                             []Option
	Groups                                              []OptGroup // choices after Options, in labelled groups
}

// Option is one choice in a radio group or select.
type Option struct{ Value, Label string }

// CheckGroup is a set of checkboxes in one fieldset, for the "checks"
// template: each box is its own form field, "1" when ticked; problems
// are reported on the group's name.
type CheckGroup struct {
	Field
	Boxes []Box
}

// Box is one checkbox.
type Box struct {
	Name, Label string
	Checked     bool
}

// ID is the control's id, which the error summary links to.
func (f Field) ID() string {
	if f.Key != "" {
		return "f-" + f.Key
	}
	return "f-" + f.Name
}

// Describe is the aria-describedby list: its hint and error.
func (f Field) Describe() string {
	var ids []string
	if f.Hint != "" {
		ids = append(ids, f.ID()+"-hint")
	}
	if f.Error != "" {
		ids = append(ids, f.ID()+"-error")
	}
	return strings.Join(ids, " ")
}

var adminFuncs = template.FuncMap{
	// field builds a Field from the page's form: field .Form "name" "Label" "text".
	"field": func(f *Form, name, label, typ string) Field {
		fd := Field{Name: name, Label: label, Type: typ}
		if f != nil {
			fd.Value, fd.Error = f.Values[name], f.Problems[name]
		}
		return fd
	},
	"required": func(f Field) Field { f.Required = true; return f },
	// checks builds a CheckGroup: checks .Form "services" "Services" "hint" "first" "1st service" ...
	"checks": func(f *Form, name, label, hint string, pairs ...string) CheckGroup {
		g := CheckGroup{Field: Field{Name: name, Label: label, Hint: hint, Required: true}}
		if f != nil {
			g.Error = f.Problems[name]
		}
		for i := 0; i+1 < len(pairs); i += 2 {
			g.Boxes = append(g.Boxes, Box{pairs[i], pairs[i+1], f != nil && f.Values[pairs[i]] == "1"})
		}
		return g
	},
	"hint": func(h string, f Field) Field { f.Hint = h; return f },
	"auto": func(a string, f Field) Field { f.Autocomplete = a; return f },
	"mode": func(m string, f Field) Field { f.Inputmode = m; return f },
	// options adds choices as value, label pairs; the field comes last,
	// as a pipeline passes it: field ... | options "A" "Team A".
	"options": func(args ...any) (Field, error) {
		if len(args)%2 != 1 {
			return Field{}, errors.New("options: want value, label pairs, then the field")
		}
		f, ok := args[len(args)-1].(Field)
		if !ok {
			return f, errors.New("options: last argument must be a Field")
		}
		for i := 0; i+1 < len(args)-1; i += 2 {
			v, _ := args[i].(string)
			l, _ := args[i+1].(string)
			f.Options = append(f.Options, Option{v, l})
		}
		return f, nil
	},
	"choices": func(os []Option, f Field) Field { f.Options = append(f.Options, os...); return f },
	// key gives a control its own id, for a page with several forms
	// that use the same field name.
	"key": func(k string, f Field) Field { f.Key = k; return f },
	"navItem": func(current, section, href, label string) navItem {
		return navItem{href, label, current == section}
	},
	"value": func(v string, f Field) Field { f.Value = v; return f },
	"prepend": func(v, label string, os []Option) []Option {
		return append([]Option{{v, label}}, os...)
	},
	"rebuildData": func(ss []lineup.Service, back, csrf string) rebuildData { return rebuildData{ss, back, csrf} },
	"grantList":   func(rows []access.GrantRow, role, csrf string) grantList { return grantList{rows, role, csrf} },
	"guideTable": func(caption string, ps []guide.Part, d *guidesData) guideTable {
		return guideTable{caption, ps, d}
	},
	"phone":   displayMobile,
	"tel":     func(m string) template.URL { return template.URL("tel:" + m) },
	"sms":     func(m string) template.URL { return template.URL("sms:" + m) },
	"eastern": eastern,
	// stampDate shows a stored UTC stamp as an Eastern date: "Jan 2, 2027".
	"stampDate": func(st string) string {
		t, err := time.Parse("2006-01-02T15:04:05Z", st)
		if err != nil {
			return st
		}
		return t.In(lineup.Zone).Format("Jan 2, 2006")
	},
	// hereArgs is one man's check-in control on the day-of view.
	"hereArgs": func(d *dayData, officerID int64, name string, here bool) hereArgs {
		return hereArgs{CSRF: d.CSRF, Service: d.Service.ID, Officer: officerID, Name: name, Here: here, Full: d.Full}
	},
	"when": func(s lineup.Service) string {
		t, err := s.StartsAt()
		if err != nil {
			return s.Date
		}
		return t.Format("Mon Jan 2, 2006, 3:04 pm")
	},
	// when2 is an occasion's date and times, e.g. "Sun Jan 3, 2027 at 9:30 am and 11:00 am".
	"when2": func(o calendar.Occasion) string { return longDate(o.Date) + " at " + times(o.Times) },
	"service_name": func(s lineup.Service) string {
		if s.Format == "evening" {
			return "Evening service"
		}
		return fmt.Sprintf("Morning, service %d", s.ServiceNo)
	},
}

// eastern shows a moment in Eastern time, e.g. "Mon Jan 4, 9:00 am".
func eastern(t time.Time) string { return t.In(lineup.Zone).Format("Mon Jan 2, 3:04 pm") }

// displayMobile shows an E.164 number for reading: "(407) 555-0101".
func displayMobile(m string) string { return officer.DisplayMobile(m) }

func asCheck(err error) (*check.Error, bool) {
	var ce *check.Error
	ok := errors.As(err, &ce)
	return ce, ok
}

// adminRoutes registers every admin screen, all behind adminOnly.
func (s *Server) adminRoutes(mux *http.ServeMux) {
	r := func(pattern string, h http.HandlerFunc) { s.adminRoute(mux, pattern, h) }
	r("GET /admin", s.admin)

	r("GET /admin/officers", s.officerList)
	r("GET /admin/officers.csv", s.officerCSV)
	r("GET /admin/officers/new", s.officerNew)
	r("POST /admin/officers", s.officerCreate)
	r("GET /admin/officers/{id}", s.officerEdit)
	r("POST /admin/officers/{id}", s.officerUpdate)
	r("GET /admin/officers/{id}/deactivate", s.officerDeactivatePage)
	r("POST /admin/officers/{id}/deactivate", s.officerDeactivate)
	r("POST /admin/officers/{id}/reactivate", s.officerReactivate)
	r("POST /admin/officers/{id}/resume-email", s.officerResumeEmail)

	r("GET /admin/staff", s.staffList)
	r("GET /admin/staff/new", s.staffNew)
	r("POST /admin/staff", s.staffCreate)
	r("GET /admin/staff/{id}", s.staffEdit)
	r("POST /admin/staff/{id}", s.staffUpdate)
	r("POST /admin/staff/{id}/deactivate", s.staffSetActive(false))
	r("POST /admin/staff/{id}/reactivate", s.staffSetActive(true))
	r("POST /admin/staff/{id}/resume-email", s.staffResumeEmail)

	r("GET /admin/roles", s.roles)
	r("POST /admin/roles", s.roleGrant)
	r("POST /admin/roles/revoke", s.roleRevoke)
	r("GET /admin/roles/totp/{person}", s.totpResetPage)
	r("POST /admin/roles/totp/{person}", s.totpReset)

	r("GET /admin/leads", s.leads)
	r("POST /admin/leads/default", s.leadDefault)
	r("POST /admin/leads/{service}", s.leadService)

	r("GET /admin/audit", s.auditLog)

	r("GET /admin/rosters/{team}", s.rosterShow)
	r("POST /admin/rosters/{team}", s.rosterSave)
	r("GET /admin/rosters/homes", s.homesShow)
	r("POST /admin/rosters/homes", s.homesSave)
	r("POST /admin/rosters/rebuild", s.rebuildDrafts)

	r("GET /admin/calendar", s.calendarView)
	r("GET /admin/calendar/new", s.occasionNew)
	r("POST /admin/calendar", s.occasionAdd)
	r("GET /admin/ligonier/{year}", s.ligonierShow)
	r("POST /admin/ligonier/{year}", s.ligonierSave)
	r("GET /admin/calendar/{key}", s.occasionShow)
	r("POST /admin/calendar/{key}", s.occasionSave)
	r("POST /admin/calendar/{key}/reset", s.occasionReset)
	r("POST /admin/calendar/{key}/remove", s.occasionRemove)

	r("GET /admin/unavailability", s.unavailList)
	r("GET /admin/unavailability/new", s.unavailNew)
	r("POST /admin/unavailability", s.unavailCreate)
	r("POST /admin/unavailability/{id}/remove", s.unavailRemove)

	r("GET /admin/evening", s.eveningList)
	r("GET /admin/evening/order", s.rotationShow)
	r("POST /admin/evening/order", s.rotationSave)
	r("GET /admin/evening/{key}", s.eveningShow)
	r("POST /admin/evening/{key}", s.eveningSave)
	r("POST /admin/evening/{key}/deacon", s.eveningDeacon)

	r("GET /admin/services/{id}", s.serviceShow)
	r("POST /admin/services/{id}/move", s.serviceMove)
	r("GET /admin/positions/{id}", s.positionShow)
	r("POST /admin/positions/{id}/place", s.positionPlace)
	r("POST /admin/positions/{id}/replace", s.positionReplace)
	r("POST /admin/positions/{id}/remove", s.positionRemove)
	r("POST /admin/positions/{id}/confirm", s.positionConfirm)

	r("GET /admin/settings", s.settingsShow)
	r("POST /admin/settings", s.settingsSave)
	r("POST /admin/settings/pause", s.settingsPause(true))
	r("POST /admin/settings/resume", s.settingsPause(false))

	r("GET /admin/alerts", s.alertsShow)
	r("POST /admin/alerts/ack-kind", s.alertAckKind)
	r("POST /admin/alerts/{id}/ack", s.alertAck)

	r("GET /admin/print/{date}", s.printDate)

	r("GET /admin/guides", s.guidesList)
	r("GET /admin/guides/{key}", s.guideShow)
	r("POST /admin/guides/{key}", s.guideSave)
	r("POST /admin/guides/{key}/reset", s.guideReset)
}

type navItem struct {
	Href, Label string
	Current     bool
}

type rebuildData struct {
	Drafts []lineup.Service
	Back   string
	CSRF   string
}

type grantList struct {
	Rows []access.GrantRow
	Role string
	CSRF string
}
