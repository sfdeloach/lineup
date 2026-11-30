package admin_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// OFF-7, OFF-8, ACC-8: an entry that would release a published position
// needs confirming; until then nothing is changed or logged. Confirmed,
// it is carried out and logged against the officer, without contact
// details. Removing it is logged too.
func TestAddRemoveUnavailability(t *testing.T) {
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	able := byName(t, d, "Elder Able")
	e := unavail.Entry{OfficerID: able.ID, From: "2027-01-03", To: "2027-01-03", First: true}

	// Refused: no services.
	_, err := admin.AddUnavailability(ctx, d, ui, unavail.Entry{OfficerID: able.ID, From: "2027-01-03", To: "2027-01-03"}, false, now)
	if p := problems(t, err); p["services"] == "" {
		t.Errorf("problems = %v", p)
	}

	_, err = admin.AddUnavailability(ctx, d, ui, e, false, now)
	var nc *admin.UnavailableNeedsConfirm
	if !errors.As(err, &nc) || len(nc.Preview.Published()) != 1 || nc.Preview.Published()[0].Position != "L1" {
		t.Fatalf("err = %v", err)
	}
	var entries, logged int
	d.QueryRow(`SELECT count(*) FROM unavailability`).Scan(&entries)
	d.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&logged)
	if entries != 0 || logged != 0 {
		t.Fatalf("unconfirmed: %d entries, %d audit entries", entries, logged)
	}

	u, err := admin.AddUnavailability(ctx, d, ui, e, true, now)
	if err != nil || len(u.Published()) != 1 {
		t.Fatalf("confirmed: %+v, %v", u, err)
	}
	got := latest(t, d)
	if got.Kind != audit.Officer || got.SubjectID != able.ID || got.Subject != "Elder Able" ||
		got.Action != "add unavailability" || got.Actor != admin.UI ||
		got.Detail != "2027-01-03, 1st service; 0 draft positions opened, 1 position released, 0 standby lists left" {
		t.Errorf("audit = %+v", got)
	}
	if strings.Contains(got.Detail, "@") {
		t.Error("audit holds contact details")
	}

	list, _ := unavail.List(ctx, d, able.ID, "2026-12-24")
	if len(list) != 1 {
		t.Fatalf("entries = %+v", list)
	}
	if _, err := admin.RemoveUnavailability(ctx, d, ui, list[0].ID, now); err != nil {
		t.Fatal(err)
	}
	got = latest(t, d)
	if got.Action != "remove unavailability" || got.Detail != "2027-01-03, 1st service; 0 draft positions restored" {
		t.Errorf("audit = %+v", got)
	}
	if _, err := admin.RemoveUnavailability(ctx, d, ui, list[0].ID, now); !errors.Is(err, unavail.ErrNotFound) {
		t.Errorf("again: %v", err)
	}
}

// A draft-only entry needs no confirming: nobody has been told.
func TestAddUnavailabilityDraftOnly(t *testing.T) {
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes); err != nil {
		t.Fatal(err)
	}
	u, err := admin.AddUnavailability(ctx, d, ui, unavail.Entry{OfficerID: byName(t, d, "Elder Able").ID,
		From: "2027-01-03", To: "2027-01-03", First: true, Second: true}, false, now)
	if err != nil || u.Drafts() != 2 {
		t.Fatalf("%+v, %v", u, err)
	}
}
