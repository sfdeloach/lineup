package admin_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/rotation"
)

// EVE-1, ACC-8: saving the preacher and TEs is logged with names only;
// a refused entry logs nothing; a morning or unknown occasion is refused.
func TestSaveEvening(t *testing.T) {
	d := dbtest.Seeded(t)
	brooks := byName(t, d, "Pastor Brooks")
	allen := byName(t, d, "Pastor Allen")

	_, err := admin.SaveEvening(ctx, d, ui, evening.Entry{Occasion: "2027-01-evening"}, false, now)
	if p := problems(t, err); p["preacher"] == "" {
		t.Errorf("no preacher: problems = %v", p)
	}
	var logged int
	d.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&logged)
	if logged != 0 {
		t.Errorf("refused entry logged %d", logged)
	}
	if _, err := admin.SaveEvening(ctx, d, ui, evening.Entry{Occasion: "2027-01-morning", Guest: true}, false, now); !errors.Is(err, admin.ErrNotEvening) {
		t.Errorf("morning occasion: %v", err)
	}
	if _, err := admin.SaveEvening(ctx, d, ui, evening.Entry{Occasion: "2027-13-evening", Guest: true}, false, now); !errors.Is(err, calendar.ErrNotFound) {
		t.Errorf("unknown occasion: %v", err)
	}

	if _, err := admin.SaveEvening(ctx, d, ui, evening.Entry{Occasion: "2027-01-evening", PreacherID: brooks.ID,
		TEs: []evening.TE{{ID: allen.ID}, {ID: brooks.ID}}}, false, now); err != nil {
		t.Fatal(err)
	}
	got := latest(t, d)
	if got.Kind != audit.Evening || got.Subject != "Communion Sunday evening, Sun Jan 17, 2027" ||
		got.Action != "enter preacher and TEs" || got.Actor != admin.UI ||
		got.Detail != "preacher: Pastor Brooks; TEs present: Pastor Allen and Pastor Brooks" {
		t.Errorf("audit = %+v", got)
	}
}

// EVE-5, EVE-10, ACC-8: the order is set by places and logged; saving
// the same order logs nothing; bad places are refused.
func TestSaveRotation(t *testing.T) {
	d := dbtest.Seeded(t)
	ms, err := rotation.Order(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	places := map[int64]string{}
	for _, m := range ms {
		places[m.OfficerID] = strconv.Itoa(m.Place)
	}
	if _, err := admin.SaveRotation(ctx, d, ui, places, now); err != nil {
		t.Fatal(err)
	}
	var logged int
	d.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&logged)
	if logged != 0 {
		t.Errorf("unchanged order logged %d", logged)
	}

	places[ms[0].OfficerID] = strconv.Itoa(len(ms))
	if _, err := admin.SaveRotation(ctx, d, ui, places, now); err != nil {
		t.Fatal(err)
	}
	got := latest(t, d)
	if got.Kind != audit.Rotation || got.Action != "set order" ||
		!strings.HasPrefix(got.Detail, "1 "+ms[1].Name+", ") ||
		!strings.Contains(got.Detail, strconv.Itoa(len(ms))+" "+ms[0].Name+";") {
		t.Errorf("audit = %+v", got)
	}

	places[ms[1].OfficerID] = "0"
	if _, err := admin.SaveRotation(ctx, d, ui, places, now); problems(t, err)[rotation.Field(ms[1].OfficerID)] == "" {
		t.Errorf("place 0 accepted: %v", err)
	}
}
