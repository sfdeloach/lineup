package flow_test

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// EVE-13, end to end: 24 evening services (2027–2028) run through the
// scheduler as serve runs them: generated 14 days ahead, entered with a
// random number of pastors, published, and started. Elders are marked
// unavailable at random, some before the draft is made and some after
// (it is picked again). Whenever an elder is picked while an available
// elder isn't, the one picked served less recently, or never.
func TestEveningFairnessEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("long simulation")
	}
	ctx := context.Background()
	d := dbtest.Seeded(t)
	r := rand.New(rand.NewPCG(13, 24))
	set, err := settings.Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	os, err := calendar.Effective(ctx, d, set.Calendar, "2027-01-01", "2028-12-31")
	if err != nil {
		t.Fatal(err)
	}
	var evenings []calendar.Occasion
	for _, o := range os {
		if o.Kind == calendar.KindEvening {
			evenings = append(evenings, o)
		}
	}
	if len(evenings) != 24 {
		t.Fatalf("%d evening occasions, want 24", len(evenings))
	}
	var tes []evening.TE
	for _, n := range []string{"Pastor Allen", "Pastor Brooks", "Pastor Carter", "Pastor Dixon"} {
		tes = append(tes, evening.TE{ID: officerID(t, d, n)})
	}
	res := rotationOrder(t, d)

	away := func(o calendar.Occasion, ids []int64, at time.Time, apply bool) map[int64]bool {
		out := map[int64]bool{}
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, id := range ids {
			if r.IntN(5) != 0 {
				continue
			}
			e, err := unavail.Add(ctx, tx, unavail.Entry{OfficerID: id, From: o.Date, To: o.Date, Evening: true},
				"admin-ui", at.In(lineup.Zone).Format(lineup.DateLayout), at)
			if err != nil {
				t.Fatal(err)
			}
			if apply {
				if _, err := flow.ApplyUnavailable(ctx, tx, e, "admin-ui", at); err != nil {
					t.Fatal(err)
				}
			}
			out[id] = true
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	last := map[int64]int{} // service index each elder last served
	for i, o := range evenings {
		day, _ := lineup.ParseDate(o.Date)
		at := func(days int, hhmm string) time.Time {
			return eastern(day.AddDate(0, 0, days).Format(lineup.DateLayout) + " " + hhmm)
		}
		// Some unavailability before the draft is made, some after.
		unavailable := away(o, res[:len(res)/2], at(-20, "10:00"), false)
		tickFull(t, d, at(-14, "00:01"))
		for id := range away(o, res[len(res)/2:], at(-14, "10:00"), true) {
			unavailable[id] = true
		}

		e := evening.Entry{Occasion: o.Key, Guest: true}
		k := r.IntN(5) // 0 to 4 pastors present
		e.TEs = append(e.TEs, tes[:k]...)
		if k > 0 && r.IntN(2) == 0 {
			e.Guest, e.PreacherID = false, tes[0].ID
		}
		tx, _ := d.BeginTx(ctx, nil)
		if _, err := flow.EnterEvening(ctx, tx, e, "admin-ui", at(-13, "10:00")); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		tickFull(t, d, at(-10, "09:00"))
		tickFull(t, d, at(-2, "17:00"))

		ss, err := lineup.ForOccasion(ctx, d, o.Key)
		if err != nil || len(ss) != 1 || ss[0].Status != lineup.Published {
			t.Fatalf("%s: %+v %v", o.Key, ss, err)
		}
		placed, _ := e.Serving()
		want := 6 - len(placed)
		picked := map[int64]bool{}
		for _, a := range byCode(t, d, ss[0]) {
			if a.OfficerID == 0 {
				continue
			}
			if o, _ := officer.Get(ctx, d, a.OfficerID); o.Office == officer.RE {
				picked[a.OfficerID] = true
			}
		}
		if len(picked) != want {
			t.Fatalf("%s: %d elders picked, want %d", o.Key, len(picked), want)
		}
		for x := range picked {
			if unavailable[x] {
				t.Fatalf("%s: unavailable elder %d picked", o.Key, x)
			}
			for _, y := range res {
				if picked[y] || unavailable[y] {
					continue
				}
				lx, xServed := last[x]
				ly, yServed := last[y]
				if xServed && (!yServed || lx > ly) {
					t.Fatalf("%s (service %d): %d (last served %d) picked over available %d (last %d, served %v)",
						o.Key, i, x, lx, y, ly, yServed)
				}
			}
		}
		tickFull(t, d, at(1, "00:01")) // after the service day (EVE-4 [S7])
		for x := range picked {
			last[x] = i
		}
		// Those who served are now at the back.
		order := rotationOrder(t, d)
		for _, x := range order[len(order)-want:] {
			if !picked[x] {
				t.Fatalf("%s: %d at the back but didn't serve; order %v", o.Key, x, order)
			}
		}
	}
	// Over 24 services everyone served.
	for _, id := range res {
		if _, ok := last[id]; !ok {
			t.Errorf("elder %d never served in 24 services", id)
		}
	}
}
