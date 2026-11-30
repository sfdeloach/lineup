package lineup_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/unavail"
)

var pastors = []string{"Pastor Allen", "Pastor Brooks", "Pastor Carter", "Pastor Dixon"}

// entryWith is a guest-preacher entry with the first k seed pastors.
func entryWith(t *testing.T, d *sql.DB, k int) evening.Entry {
	t.Helper()
	e := evening.Entry{Occasion: occ, Guest: true}
	for _, n := range pastors[:k] {
		e.TEs = append(e.TEs, evening.TE{ID: id(t, d, n), Name: n})
	}
	return e
}

func publish(t *testing.T, d *sql.DB, s lineup.Service) lineup.Service {
	t.Helper()
	if _, err := d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	s.Status = lineup.Published
	return s
}

// change plans and applies a new entry to a published evening lineup.
func change(t *testing.T, d *sql.DB, s lineup.Service, e evening.Entry) lineup.EveningChange {
	t.Helper()
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := evening.Save(ctx, tx, e, "admin-ui", time.Now()); err != nil {
		t.Fatal(err)
	}
	e, err = evening.Get(ctx, tx, occ)
	if err != nil {
		t.Fatal(err)
	}
	c, err := lineup.PlanEvening(ctx, tx, s, e)
	if err != nil {
		t.Fatal(err)
	}
	if err := lineup.ApplyEvening(ctx, tx, c, "admin-ui"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return c
}

func byCode(t *testing.T, d *sql.DB, s lineup.Service) map[string]lineup.Assignment {
	t.Helper()
	m := map[string]lineup.Assignment{}
	for _, a := range assignments(t, d, s) {
		m[a.Position.Code] = a
	}
	return m
}

// EVE-7, EVE-8, EVE-2: from every number of TEs serving (0 to 3) to
// every other, the published lineup ends up as a fresh one would be:
// the TEs by name from the transept, and the REs the first in the order,
// Wayside first. Fewer RE spots drop the REs picked last; more add the
// next in the order. Nobody is in the service twice.
func TestPlanEveningEveryCount(t *testing.T) {
	for from := 0; from <= 3; from++ {
		for to := 0; to <= 3; to++ {
			if from == to {
				continue
			}
			t.Run(fmt.Sprintf("%d to %d", from, to), func(t *testing.T) {
				d := seeded(t)
				enter(t, d, entryWith(t, d, from))
				s, f := generateEvening(t, d)
				s = publish(t, d, s)
				ord := order(t, d)
				c := change(t, d, s, entryWith(t, d, to))

				drops, adds := c.Of(lineup.SpotDrop), c.Of(lineup.SpotAdd)
				if len(drops) != max(0, to-from) || len(adds) != max(0, from-to) || len(c.Of(lineup.SpotOpen)) != 0 {
					t.Errorf("drops %d, adds %d, opens %d", len(drops), len(adds), len(c.Of(lineup.SpotOpen)))
				}
				last := f.Picked[len(f.Picked)-len(drops):] // the REs picked last
				for _, sc := range drops {
					if !slices.Contains(last, sc.From.ID) {
						t.Errorf("dropped %s, want one of the last %d picked", sc.From.Name, len(drops))
					}
				}
				teCodes, reCodes := evening.Spots(to)
				got := byCode(t, d, s)
				for i, code := range teCodes {
					if a := got[code]; a.Name != pastors[i] || a.State != lineup.Confirmed {
						t.Errorf("%s = %s %s, want %s confirmed", code, a.Name, a.State, pastors[i])
					}
				}
				for i, code := range reCodes {
					if a := got[code]; a.OfficerID != ord[i] {
						t.Errorf("%s = %s, want order[%d]", code, a.Name, i)
					}
				}
				seen := map[int64]bool{}
				for _, a := range got {
					if a.OfficerID != 0 && seen[a.OfficerID] {
						t.Errorf("%s twice", a.Name)
					}
					seen[a.OfficerID] = true
				}
			})
		}
	}
}

// EVE-1: swapping one TE for another, or choosing who of four stands
// down (EVE-9), only moves TEs: nobody is told.
func TestPlanEveningTEsOnly(t *testing.T) {
	d := seeded(t)
	enter(t, d, entryWith(t, d, 2))
	s, _ := generateEvening(t, d)
	s = publish(t, d, s)
	e := entryWith(t, d, 3)
	e.TEs = e.TEs[1:] // Brooks and Carter, not Allen
	c := change(t, d, s, e)
	if c.Told() || len(c.Of(lineup.SpotMove)) != 2 {
		t.Errorf("swap: %+v", c.Spots)
	}
	got := byCode(t, d, s)
	if got["LT"].Name != "Pastor Brooks" || got["LS"].Name != "Pastor Carter" {
		t.Errorf("LT %s, LS %s", got["LT"].Name, got["LS"].Name)
	}

	c = change(t, d, s, entryWith(t, d, 4))
	if len(c.Of(lineup.SpotDrop)) != 1 || len(c.Extra) != 1 || c.Extra[0].Name != "Pastor Dixon" || c.Chosen {
		t.Errorf("four: %+v, extra %v", c.Spots, c.Extra)
	}
	e = entryWith(t, d, 4)
	e.StandsDown = id(t, d, "Pastor Allen")
	c = change(t, d, s, e)
	if c.Told() || !c.Chosen || c.Extra[0].Name != "Pastor Allen" {
		t.Errorf("Allen stands down: %+v, extra %v", c.Spots, c.Extra)
	}
	got = byCode(t, d, s)
	if got["LT"].Name != "Pastor Brooks" || got["LS"].Name != "Pastor Carter" || got["LC"].Name != "Pastor Dixon" {
		t.Errorf("after the choice: %s, %s, %s", got["LT"].Name, got["LS"].Name, got["LC"].Name)
	}
}

// EVE-7: a TE taking a spot that is open drops nobody; one held by a man
// who claimed it drops him, the claimer.
func TestPlanEveningOpenAndClaimed(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, entryWith(t, d, 1))
	s, f := generateEvening(t, d)
	s = publish(t, d, s)
	last := f.Picked[len(f.Picked)-1] // holds LS
	tx, _ := d.BeginTx(ctx, nil)
	if _, err := lineup.Release(ctx, tx, byCode(t, d, s)["LS"].ID, last, "test"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	c := change(t, d, s, entryWith(t, d, 2))
	if len(c.Spots) != 1 || c.Spots[0].Kind != lineup.SpotTake || c.Spots[0].Code != "LS" {
		t.Errorf("open LS: %+v", c.Spots)
	}

	// Back to one TE: LS goes to the next RE, which is the man who
	// released it (he keeps his place). Then a claimer takes LC.
	c = change(t, d, s, entryWith(t, d, 1))
	if adds := c.Of(lineup.SpotAdd); len(adds) != 1 || adds[0].To.ID != last {
		t.Errorf("re-add: %+v", c.Spots)
	}
	ord := order(t, d)
	claimer := ord[len(ord)-1]
	tx, _ = d.BeginTx(ctx, nil)
	lc := byCode(t, d, s)["LC"]
	if _, err := lineup.Release(ctx, tx, lc.ID, lc.OfficerID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := lineup.Claim(ctx, tx, lc.ID, claimer, "test"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	c = change(t, d, s, entryWith(t, d, 3))
	drops := c.Of(lineup.SpotDrop)
	if len(drops) != 2 || drops[0].From.ID != last || drops[1].From.ID != claimer || drops[1].From.State != lineup.Confirmed {
		t.Errorf("drops: %+v", drops)
	}
}

// EVE-8: the RE added skips men unavailable, men in an earlier evening
// not yet started, and men already serving; with nobody left the spot
// opens.
func TestPlanEveningAddSkipsAndOpens(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, entryWith(t, d, 3))
	s, f := generateEvening(t, d)
	s = publish(t, d, s)
	ord := order(t, d)
	next := ord[len(f.Picked)]
	if _, err := unavail.Add(ctx, d, unavail.Entry{OfficerID: next, From: s.Date, To: s.Date, Evening: true},
		"test", "2027-01-01", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := change(t, d, s, entryWith(t, d, 2))
	if adds := c.Of(lineup.SpotAdd); len(adds) != 1 || adds[0].To.ID != ord[len(f.Picked)+1] || adds[0].Code != "LC" {
		t.Errorf("add: %+v", c.Spots)
	}
	if order(t, d)[len(f.Picked)] != next {
		t.Error("the unavailable man lost his place")
	}
	// Everyone else unavailable: the freed spots open.
	for _, x := range ord {
		if byCode(t, d, s)["WT"].OfficerID == x {
			continue
		}
		unavail.Add(ctx, d, unavail.Entry{OfficerID: x, From: s.Date, To: s.Date, Evening: true}, "test", "2027-01-01", time.Now())
	}
	c = change(t, d, s, entryWith(t, d, 0))
	if opens := c.Of(lineup.SpotOpen); len(opens) != 2 || opens[0].Code != "LT" || opens[1].Code != "LS" {
		t.Errorf("opens: %+v", c.Spots)
	}
	if got := byCode(t, d, s); got["LT"].State != lineup.Open || got["LT"].OfficerID != 0 {
		t.Errorf("LT = %+v", got["LT"])
	}
}

// PlanEvening is for published evening lineups only.
func TestPlanEveningDraftRefused(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, entryWith(t, d, 1))
	s, _ := generateEvening(t, d)
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := lineup.PlanEvening(ctx, tx, s, entryWith(t, d, 2)); err == nil {
		t.Error("draft: want an error")
	}
}

// EVE-12, CRC-4: the administrator places an active, available deacon in
// an open position of a published evening lineup, and nowhere else.
func TestPlaceDeacon(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, entryWith(t, d, 1))
	s, f := generateEvening(t, d)
	place := func(code string, who int64) (lineup.Assignment, error) {
		tx, _ := d.BeginTx(ctx, nil)
		defer tx.Rollback()
		a, err := lineup.PlaceDeacon(ctx, tx, byCode(t, d, s)[code].ID, who, "admin-ui")
		if err == nil {
			err = tx.Commit()
		}
		return a, err
	}
	cole := id(t, d, "Deacon Cole")
	ls := byCode(t, d, s)["LS"]
	tx, _ := d.BeginTx(ctx, nil)
	lineup.Release(ctx, tx, ls.ID, ls.OfficerID, "test")
	tx.Commit()
	if _, err := place("LS", cole); !errors.Is(err, lineup.ErrNotPublishedEvening) {
		t.Errorf("draft: %v", err)
	}
	s = publish(t, d, s)
	if _, err := place("WT", cole); !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("held position: %v", err)
	}
	if _, err := place("LS", f.Picked[0]); !errors.Is(err, lineup.ErrNotDeacon) {
		t.Errorf("an RE: %v", err)
	}
	crane := id(t, d, "Deacon Crane")
	unavail.Add(ctx, d, unavail.Entry{OfficerID: crane, From: s.Date, To: s.Date, Evening: true}, "test", "2027-01-01", time.Now())
	if _, err := place("LS", crane); !errors.Is(err, unavail.ErrUnavailable) {
		t.Errorf("unavailable: %v", err)
	}
	a, err := place("LS", cole)
	if err != nil || a.OfficerID != cole || a.State != lineup.Assigned || a.UpdatedBy != "admin-ui" {
		t.Fatalf("placed: %+v, %v", a, err)
	}
	wt := byCode(t, d, s)["WT"]
	tx, _ = d.BeginTx(ctx, nil)
	lineup.Release(ctx, tx, wt.ID, wt.OfficerID, "test")
	tx.Commit()
	if _, err := place("WT", cole); !errors.Is(err, lineup.ErrAlreadyServing) {
		t.Errorf("twice: %v", err)
	}
}
