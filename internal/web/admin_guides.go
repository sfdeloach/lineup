package web

import (
	"errors"
	"net/http"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/guide"
)

// The position guide screens (GEN-9): every guide part, shared ones
// first, and a page to edit each part or reset it to Lineup's text.

type guidesData struct {
	Page
	Shared    []guide.Part
	Positions []guide.Part
}

// Changed is when and by whom a part was last edited, Eastern.
func (guidesData) Changed(p guide.Part) string { return eastern(p.UpdatedAt) }

// guideTable is one table of parts on the guides page.
type guideTable struct {
	Caption string
	Parts   []guide.Part
	Data    *guidesData
}

type guideEditData struct {
	Page
	Part guide.Part
	Uses string // which guides show this part
}

// Changed is when and by whom the part was last edited, Eastern.
func (guideEditData) Changed(p guide.Part) string { return eastern(p.UpdatedAt) }

func (s *Server) guidesList(w http.ResponseWriter, r *http.Request) {
	ps, err := guide.List(r.Context(), s.DB)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &guidesData{Page: s.page(r, "Position guides", "guides")}
	d.Shared, d.Positions = ps[:len(guide.Shared)], ps[len(guide.Shared):]
	s.renderAdmin(w, r, http.StatusOK, "guides", d)
}

// guideUses says which guides show a part.
func guideUses(key string) string {
	switch key {
	case guide.Stack:
		return "the guides for morning positions 1 to 9 on both sides, above each position's own part"
	case guide.Ten:
		return "the guides for Lakeside 10 and Wayside 10, above each position's own part"
	case guide.Evening:
		return "the guides for the six evening positions, above each position's own part"
	case guide.Standby:
		return "the guide for standing by, linked from the standby emails"
	}
	return "this position's guide, below the part it shares with similar positions"
}

func (s *Server) guideShow(w http.ResponseWriter, r *http.Request) {
	s.guidePage(w, r, http.StatusOK, nil)
}

// guidePage shows a part's edit form; f holds a refused form's values.
func (s *Server) guidePage(w http.ResponseWriter, r *http.Request, status int, f *Form) {
	key := r.PathValue("key")
	p, err := guide.Get(r.Context(), s.DB, key)
	if errors.Is(err, guide.ErrNoPart) {
		s.notFound(w, r, "guide")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := &guideEditData{Page: s.page(r, "Guide: "+p.Title, "guides"), Part: p, Uses: guideUses(key)}
	if f == nil {
		f = newForm("body")
		f.Values["body"] = p.Body
	}
	d.Form = f
	s.renderAdmin(w, r, status, "guide-edit", d)
}

func (s *Server) guideSave(w http.ResponseWriter, r *http.Request) {
	f, err := parseForm(w, r, "body")
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	key := r.PathValue("key")
	_, err = admin.SaveGuide(r.Context(), s.DB, actor(r), key, f.Get("body"), s.now())
	switch {
	case errors.Is(err, guide.ErrNoPart):
		s.notFound(w, r, "guide")
	case f.Refuse(err):
		s.guidePage(w, r, http.StatusUnprocessableEntity, f)
	case err != nil:
		s.serverError(w, r, err)
	default:
		redirect(w, r, "/admin/guides/"+key, "guide-saved")
	}
}

func (s *Server) guideReset(w http.ResponseWriter, r *http.Request) {
	if _, err := parseForm(w, r); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	key := r.PathValue("key")
	err := admin.ResetGuide(r.Context(), s.DB, actor(r), key, s.now())
	switch {
	case errors.Is(err, guide.ErrNoPart):
		s.notFound(w, r, "guide")
	case err != nil:
		s.serverError(w, r, err)
	default:
		redirect(w, r, "/admin/guides/"+key, "guide-reset")
	}
}
