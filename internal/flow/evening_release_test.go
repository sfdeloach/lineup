package flow_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// act uses a fresh link for one action, as the man would by tapping it
// and pressing its button (ACC-5).
func act(t *testing.T, d *sql.DB, a lineup.Assignment, serviceID, officerID int64, action string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	expires := eastern("2027-01-17 18:00")
	var link string
	var err error
	if token.OnService(action) {
		link, err = token.NewForService(ctx, d, serviceID, officerID, action, expires)
	} else {
		link, err = token.New(ctx, d, a.ID, officerID, action, expires)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Apply(ctx, d, link, at); err != nil {
		t.Fatalf("%s by %d: %v", action, officerID, err)
	}
}

// offeredTo lists who has been offered an evening position, by tier.
func offeredTo(t *testing.T, d *sql.DB, assignmentID int64, tier int) []int64 {
	t.Helper()
	rows, err := d.Query(`SELECT f.officer_id FROM offers f JOIN openings o ON o.id = f.opening_id
		WHERE o.assignment_id = ? AND f.tier = ? ORDER BY f.officer_id`, assignmentID, tier)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := scanAll(rows)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func scanAll(rows *sql.Rows) ([]int64, error) {
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// CRC-4, CRC-5, CRC-6, CRC-7, STB-5, EVE-4 end to end on one published
// evening: a release goes to standby first, then, a day later, to every
// available RE not serving, never to pastors, deacons, the releaser or a
// man unavailable; an RE claims from that tier; inside the last 72 hours
// the wait is 4 hours and a standby man claims; after the deadline a
// release goes to the administrators and the lead, unoffered. At the
// start, the men then serving (claimers included) move to the back and
// every releaser keeps his place.
func TestEveningReleaseTiers(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	order := rotationOrder(t, d) // order[0..4] serve: WT, WS, WC, LC, LS
	m := byCode(t, d, s)
	standbyMan, away, claimer := order[6], order[7], order[8]
	act(t, d, lineup.Assignment{}, s.ID, standbyMan, token.StandbyJoin, eastern("2027-01-07 12:00"))
	if _, err := unavail.Add(ctx, d, unavail.Entry{OfficerID: away, From: "2027-01-17", To: "2027-01-17", Evening: true},
		"test", "2027-01-07", eastern("2027-01-07 12:00")); err != nil {
		t.Fatal(err)
	}

	// A release a week out: standby only.
	ws := m["WS"]
	act(t, d, ws, s.ID, order[1], token.Release, eastern("2027-01-08 10:00"))
	if got := offeredTo(t, d, ws.ID, offer.Standby); !slices.Equal(got, []int64{standbyMan}) {
		t.Errorf("standby tier = %v, want only the standby man", got)
	}
	tickFull(t, d, eastern("2027-01-09 09:59"))
	if got := offeredTo(t, d, ws.ID, offer.Second); len(got) != 0 {
		t.Fatalf("RE tier early: %v", got)
	}
	tickFull(t, d, eastern("2027-01-09 10:00"))
	res := offeredTo(t, d, ws.ID, offer.Second)
	var want []int64
	for _, x := range order {
		serving := false
		for _, a := range byCode(t, d, s) {
			serving = serving || a.OfficerID == x
		}
		if !serving && x != order[1] && x != away && x != standbyMan {
			want = append(want, x)
		}
	}
	slices.Sort(want)
	if !slices.Equal(res, want) {
		t.Errorf("RE tier = %v, want %v", res, want)
	}
	for _, x := range res {
		if o, _ := officer.Get(ctx, d, x); o.Office != officer.RE {
			t.Errorf("offered to %s, a %s", o.Name, o.Office)
		}
	}
	act(t, d, ws, s.ID, claimer, token.Claim, eastern("2027-01-09 12:00"))
	if a := byCode(t, d, s)["WS"]; a.OfficerID != claimer || a.State != lineup.Confirmed {
		t.Errorf("WS after claim = %+v", a)
	}

	// Inside the last 72 hours: the standby tier waits 4 hours, and the
	// standby man claims.
	wc := m["WC"]
	at := eastern("2027-01-14 20:00")
	act(t, d, wc, s.ID, order[2], token.Release, at)
	os, _ := offer.ForService(ctx, d, s.ID)
	var next time.Time
	for _, o := range os {
		if o.AssignmentID == wc.ID {
			next = o.NextAt
		}
	}
	if !next.Equal(at.Add(4 * time.Hour)) {
		t.Errorf("next tier at %v, want 4 hours on", next.In(lineup.Zone))
	}
	act(t, d, wc, s.ID, standbyMan, token.Claim, eastern("2027-01-14 21:00"))

	// After the deadline: to the administrators and the lead, unoffered.
	tickFull(t, d, eastern("2027-01-15 17:00"))
	sent(t, d)
	wt := m["WT"]
	act(t, d, wt, s.ID, order[0], token.Release, eastern("2027-01-16 10:00"))
	q := queued(t, d)
	if len(q["late-release"]) == 0 || len(q["offer"]) != 0 {
		t.Errorf("late release queued %v", q)
	}

	// After the service day: the four then serving move to the back, in
	// order; the three who released keep their places.
	tickFull(t, d, eastern("2027-01-18 00:01"))
	served := []int64{order[3], order[4], standbyMan, claimer}
	var after []int64
	for _, x := range order {
		if !slices.Contains(served, x) {
			after = append(after, x)
		}
	}
	after = append(after, served...)
	if got := rotationOrder(t, d); !slices.Equal(got, after) {
		t.Errorf("order after the start = %v, want %v", got, after)
	}
}
