package rotation_test

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/rotation"
)

var now = time.Date(2027, 1, 17, 23, 0, 0, 0, time.UTC)

// EVE-3: the first available men are taken; skipped men keep their place.
func TestPick(t *testing.T) {
	order := []int64{1, 2, 3, 4, 5}
	got := rotation.Pick(order, map[int64]bool{2: true, 4: true}, 2)
	if !slices.Equal(got, []int64{1, 3}) {
		t.Errorf("Pick = %v, want [1 3]", got)
	}
	if got := rotation.Pick(order, map[int64]bool{1: true, 2: true, 3: true}, 4); !slices.Equal(got, []int64{4, 5}) {
		t.Errorf("Pick short = %v, want [4 5]", got)
	}
	// EVE-4: only the men who served move, in their order.
	if got := rotation.Back(order, []int64{3, 1}); !slices.Equal(got, []int64{2, 4, 5, 1, 3}) {
		t.Errorf("Back = %v, want [2 4 5 1 3]", got)
	}
}

// EVE-13: no available RE is picked a second time before every available
// RE ahead of him has been picked. 24 evening services, 13 REs, random
// unavailability and a random number of RE spots, over several seeds.
func TestFairnessSimulation(t *testing.T) {
	for seed := uint64(1); seed <= 50; seed++ {
		r := rand.New(rand.NewPCG(seed, 2027))
		order := make([]int64, 13)
		for i := range order {
			order[i] = int64(i + 1)
		}
		r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })

		type service struct {
			before []int64 // the order when picked
			away   map[int64]bool
			picked []int64
		}
		var hist []service
		last := map[int64]int{} // service index each man last served; absent = never
		for t0 := range 24 {
			away := map[int64]bool{}
			for _, id := range order {
				if r.IntN(4) == 0 {
					away[id] = true
				}
			}
			n := 3 + r.IntN(4) // 3 to 6 RE spots (0 to 3 TEs)
			picked := rotation.Pick(order, away, n)
			hist = append(hist, service{slices.Clone(order), away, picked})

			for _, x := range picked {
				// Recency: whenever X is picked and an available Y isn't,
				// X last served before Y (or never).
				for _, y := range order {
					if away[y] || slices.Contains(picked, y) {
						continue
					}
					lx, xok := last[x]
					ly, yok := last[y]
					if xok && (!yok || lx > ly) {
						t.Fatalf("seed %d service %d: %d (last %d) picked over available %d (last %v/%v)",
							seed, t0, x, lx, y, ly, yok)
					}
				}
				// The requirement as written: every RE ahead of X when he
				// was last picked, and available now, has been picked since.
				s, ok := last[x]
				if !ok {
					continue
				}
				ahead := hist[s].before[:slices.Index(hist[s].before, x)]
				for _, y := range ahead {
					if away[y] {
						continue
					}
					served := false
					for u := s; u <= t0; u++ {
						served = served || slices.Contains(hist[u].picked, y)
					}
					if !served {
						t.Fatalf("seed %d service %d: %d picked again before %d, who was ahead of him", seed, t0, x, y)
					}
				}
			}
			for _, x := range picked {
				last[x] = t0
			}
			order = rotation.Back(order, picked)
		}
	}
}

func ids(t *testing.T, d *sql.DB) []int64 {
	t.Helper()
	ms, err := rotation.Order(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return rotation.IDs(ms)
}

func res(t *testing.T, d *sql.DB) []int64 {
	t.Helper()
	rows, err := d.Query(`SELECT id FROM officers WHERE office = 'RE' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// EVE-5: before anything is set every RE is in the order, in the order
// added; a new RE joins at the back; a returning RE keeps his old place.
func TestOrderNewAndReturning(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	all := res(t, d)
	if got := ids(t, d); !slices.Equal(got, all) {
		t.Fatalf("initial order = %v, want %v", got, all)
	}
	var n int
	d.QueryRow(`SELECT count(*) FROM rotation`).Scan(&n)
	if n != 0 {
		t.Fatalf("reading the order wrote %d rows", n)
	}

	// Set a starting order: reverse.
	places := map[int64]string{}
	for i, id := range all {
		places[id] = itoa(len(all) - i)
	}
	if _, _, err := rotation.SetOrder(ctx, d, places); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(all)
	slices.Reverse(want)
	if got := ids(t, d); !slices.Equal(got, want) {
		t.Fatalf("set order = %v, want %v", got, want)
	}

	// Deactivate the third man: he drops out, the rest close up.
	third := want[2]
	if err := officer.SetActive(ctx, d, third, false); err != nil {
		t.Fatal(err)
	}
	// A new RE joins at the back.
	nw, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Newman", Office: officer.RE, Active: true,
		Email: "elder.newman@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(t, d)
	if got[len(got)-1] != nw.ID || slices.Contains(got, third) {
		t.Fatalf("order = %v: want %d at the back and %d gone", got, nw.ID, third)
	}
	// Move the first man to the back while the third is away.
	ms, _ := rotation.Order(ctx, d)
	places = map[int64]string{}
	for _, m := range ms {
		places[m.OfficerID] = itoa(m.Place)
	}
	places[ms[0].OfficerID] = itoa(len(ms))
	if _, _, err := rotation.SetOrder(ctx, d, places); err != nil {
		t.Fatal(err)
	}
	// He returns: back in third place among those who were ahead of him.
	if err := officer.SetActive(ctx, d, third, true); err != nil {
		t.Fatal(err)
	}
	got = ids(t, d)
	if i := slices.Index(got, third); i != 1 || got[0] != want[1] {
		t.Errorf("returning RE at %d in %v, want just after %d", i, got, want[1])
	}
}

func itoa(n int) string { return string(rune('0'+n/10)) + string(rune('0'+n%10)) }

// EVE-10: a man moved to a taken place lands on it, moving up or down;
// places must be 1 to the number of REs.
func TestSetOrderChecksAndTies(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	all := res(t, d)
	n := len(all)
	move := func(id int64, to int) {
		t.Helper()
		ms, _ := rotation.Order(ctx, d)
		places := map[int64]string{}
		for _, m := range ms {
			places[m.OfficerID] = itoa(m.Place)
		}
		places[id] = itoa(to)
		if _, _, err := rotation.SetOrder(ctx, d, places); err != nil {
			t.Fatal(err)
		}
		if got := ids(t, d); got[to-1] != id {
			t.Fatalf("moved %d to %d, order = %v", id, to, got)
		}
	}
	move(all[0], n)   // first to last: down past a man keeping his place
	move(all[n-1], 2) // the old last to second: up past one
	want := append(append([]int64{all[1], all[n-1]}, all[2:n-1]...), all[0])
	places := map[int64]string{}
	if got := ids(t, d); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	// Everyone the same: nobody moves ahead of a man moving the same way.
	ms, _ := rotation.Order(ctx, d)
	for _, m := range ms {
		places[m.OfficerID] = itoa(m.Place)
	}
	if _, _, err := rotation.SetOrder(ctx, d, places); err != nil {
		t.Fatal(err)
	}
	if got := ids(t, d); !slices.Equal(got, want) {
		t.Errorf("unchanged places moved men: %v", got)
	}
	places[all[0]] = "99"
	places[all[1]] = "x"
	_, _, err := rotation.SetOrder(ctx, d, places)
	var ce *check.Error
	if !errors.As(err, &ce) || len(ce.Problems) != 2 || ce.Problems[rotation.Field(all[0])] == "" {
		t.Errorf("bad places: err = %v", err)
	}
}

func evening(t *testing.T, d *sql.DB, date, status string) int64 {
	t.Helper()
	r, err := d.Exec(`INSERT INTO services (date, start_time, format, service_no, deacon_team, status)
		VALUES (?, '18:00', 'evening', 1, 'A', ?)`, date, status)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	return id
}

func hold(t *testing.T, d *sql.DB, sid int64, code string, officerID int64, state string) {
	t.Helper()
	var who any = officerID
	if officerID == 0 {
		who = nil
	}
	if _, err := d.Exec(`INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
		SELECT ?, id, ?, ?, 'test' FROM positions WHERE code = ?`, sid, who, state, code); err != nil {
		t.Fatal(err)
	}
}

// EVE-4: at the start, men holding a position move to the back in their
// order, once; a man who released keeps his place.
func TestAdvance(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	all := res(t, d)
	sid := evening(t, d, "2027-01-17", "published")
	hold(t, d, sid, "WT", all[2], "confirmed")
	hold(t, d, sid, "WS", all[0], "assigned")
	hold(t, d, sid, "WC", 0, "open") // all[1] released this one
	moved, err := rotation.Advance(ctx, d, sid, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(moved, []int64{all[0], all[2]}) {
		t.Errorf("moved = %v", moved)
	}
	want := append(append([]int64{all[1]}, all[3:]...), all[0], all[2])
	if got := ids(t, d); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if moved, _ := rotation.Advance(ctx, d, sid, now); moved != nil {
		t.Errorf("second advance moved %v", moved)
	}
	// A cancelled service moves nobody.
	c := evening(t, d, "2027-02-21", "cancelled")
	hold(t, d, c, "WT", all[1], "cancelled")
	if moved, _ := rotation.Advance(ctx, d, c, now); moved != nil {
		t.Errorf("cancelled service moved %v", moved)
	}
}

// EVE-3: unavailable men are skipped, and so are men picked for an
// earlier evening service that hasn't started.
func TestPicksSkip(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	all := res(t, d)
	if _, err := d.Exec(`INSERT INTO unavailability (officer_id, from_date, to_date, first, second, evening, created_at, created_by)
		VALUES (?, '2027-02-01', '2027-02-28', 0, 0, 1, 'x', 'test')`, all[0]); err != nil {
		t.Fatal(err)
	}
	early := evening(t, d, "2027-02-14", "published")
	hold(t, d, early, "WT", all[1], "assigned")
	got, err := rotation.Picks(ctx, d, "2027-02-21", "18:00", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, all[2:5]) {
		t.Errorf("Picks = %v, want %v", got, all[2:5])
	}
	// The earlier service itself isn't held back by its own picks.
	got, _ = rotation.Picks(ctx, d, "2027-02-14", "18:00", early, 1)
	if !slices.Equal(got, all[1:2]) {
		t.Errorf("Picks for the earlier service = %v, want %v", got, all[1:2])
	}
}
