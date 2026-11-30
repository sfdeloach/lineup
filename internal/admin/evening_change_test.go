package admin_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
)

func eastern(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, lineup.Zone)
	if err != nil {
		panic(err)
	}
	return t
}

func te(t *testing.T, d *sql.DB, name string) evening.TE {
	t.Helper()
	o, err := officer.ByName(ctx, d, name)
	if err != nil {
		t.Fatal(err)
	}
	return evening.TE{ID: o.ID, Name: o.Name}
}

// EVE-1, EVE-7: a change to a published evening that tells anyone is
// confirmed first: unconfirmed, nothing changes or is logged; confirmed,
// it is made, and the audit entry counts the positions without naming
// who moved (ACC-8, REC-2). A change that only moves pastors needs no
// confirming.
func TestSaveEveningPublishedConfirm(t *testing.T) {
	d := dbtest.Seeded(t)
	at := eastern("2027-01-04 09:00")
	if _, err := flow.Generate(ctx, d, at); err != nil {
		t.Fatal(err)
	}
	e := evening.Entry{Occasion: "2027-01-evening", Guest: true, TEs: []evening.TE{te(t, d, "Pastor Allen")}}
	if _, err := admin.SaveEvening(ctx, d, ui, e, false, at); err != nil {
		t.Fatal(err)
	}
	ss, _ := lineup.ForOccasion(ctx, d, "2027-01-evening")
	tx, _ := d.BeginTx(ctx, nil)
	if _, err := flow.PublishService(ctx, tx, ss[0], eastern("2027-01-07 09:00")); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	before := latest(t, d)
	lineupOf := func() string {
		as, _ := lineup.Assignments(ctx, d, ss[0].ID)
		var b strings.Builder
		for _, a := range as {
			b.WriteString(a.Position.Code + "=" + a.Name + ";")
		}
		return b.String()
	}
	was := lineupOf()

	e.TEs = append(e.TEs, te(t, d, "Pastor Brooks"))
	_, err := admin.SaveEvening(ctx, d, ui, e, false, eastern("2027-01-09 10:00"))
	var nc *admin.EveningNeedsConfirm
	if !errors.As(err, &nc) || len(nc.Entered.Changed.Lines) != 1 || !strings.Contains(nc.Entered.Changed.Lines[0], "no longer needed") {
		t.Fatalf("unconfirmed: %v", err)
	}
	if lineupOf() != was || latest(t, d).ID != before.ID {
		t.Fatal("an unconfirmed change changed something")
	}
	if got, _ := evening.Get(ctx, d, "2027-01-evening"); len(got.TEs) != 1 {
		t.Error("the entry was saved unconfirmed")
	}

	r, err := admin.SaveEvening(ctx, d, ui, e, true, eastern("2027-01-09 10:00"))
	if err != nil || r.Changed == nil {
		t.Fatalf("confirmed: %+v, %v", r, err)
	}
	if lineupOf() == was {
		t.Error("confirmed change not made")
	}
	got := latest(t, d)
	if !strings.HasSuffix(got.Detail, "; published lineup changed: 1 position") || strings.Contains(got.Detail, "Elder") {
		t.Errorf("audit detail = %q", got.Detail)
	}

	// Swapping one pastor for another tells nobody: no confirming.
	e.TEs = []evening.TE{te(t, d, "Pastor Carter"), te(t, d, "Pastor Brooks")}
	if _, err := admin.SaveEvening(ctx, d, ui, e, false, eastern("2027-01-09 11:00")); err != nil {
		t.Errorf("pastors only: %v", err)
	}
}
