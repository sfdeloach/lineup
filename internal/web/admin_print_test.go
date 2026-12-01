package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/evening"
)

// DAY-4: a date's final lineup prints, each service on its own sheet,
// with positions, names, status, trays, standby and the day-of lead,
// names only (ACC-7). Opening it changes nothing (ACC-5).
func TestPrintDate(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	able := f.officer(t, "Elder Able") // has a mobile in the seed
	if err := dayof.SetDefault(ctx, f.d, able.ID); err != nil {
		t.Fatal(err)
	}
	baker := f.officer(t, "Deacon Baker")
	if _, err := f.d.Exec(`INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, '2026-12-24T12:00:00Z')`,
		f.ss[1].ID, baker.ID); err != nil {
		t.Fatal(err)
	}
	w7 := f.at(t, 0, "W7")
	if _, err := f.d.Exec(`UPDATE assignments SET officer_id = NULL, state = 'open' WHERE id = ?`, w7.ID); err != nil {
		t.Fatal(err)
	}
	before := f.count(t, `SELECT count(*) FROM assignments WHERE state = 'open'`)

	code, body := f.get(t, "/admin/print/2027-01-03")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, body, "Final lineup: Sunday, January 3, 2027", "1st service, 9:30 am", "2nd service, 11:00 am",
		"Draft: not yet published", "Day-of lead: Elder Able", "Lakeside 1 (L1)", "1 bread, 2 wine",
		"<strong>OPEN</strong>", "Deacon Baker", "Nobody on standby.", `class="print-service"`)
	if n := strings.Count(body, `class="print-service"`); n != 2 {
		t.Errorf("%d services, want 2", n)
	}
	for _, bad := range []string{"tel:", "@example.org", "555-0101", "+1407"} {
		if strings.Contains(body, bad) {
			t.Errorf("print page shows contact detail %q", bad)
		}
	}
	if after := f.count(t, `SELECT count(*) FROM assignments WHERE state = 'open'`); after != before {
		t.Error("opening the print page changed the lineup")
	}

	// The Lineups and service pages link to it.
	_, body = f.get(t, "/admin")
	want(t, body, `href="/admin/print/2027-01-03"`)

	// Evening: the preacher and the deacon assistants' line (EVE-11), no trays.
	s := f.generateJanEvening(t)
	if _, err := evening.Save(ctx, f.d, evening.Entry{Occasion: s.Occasion, Guest: true}, "test", now); err != nil {
		t.Fatal(err)
	}
	code, body = f.get(t, "/admin/print/2027-01-17")
	if code != http.StatusOK {
		t.Fatalf("evening: %d", code)
	}
	want(t, body, "Evening service, 6:00 pm", "Preacher: a guest preacher", "Arranged by the on-duty deacon team",
		"Lakeside transept (LT)")
	if strings.Contains(body, "Trays") {
		t.Error("evening print shows trays")
	}

	for _, p := range []string{"/admin/print/2027-02-30", "/admin/print/2027-01-04"} {
		if code, _ := f.get(t, p); code != http.StatusNotFound {
			t.Errorf("%s: %d", p, code)
		}
	}
}
