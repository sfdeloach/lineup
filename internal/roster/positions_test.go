package roster_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/roster"
)

// GEN-8: tray counts are stored as data for each position number and
// match SPEC §1.3, the same on both sides.
func TestMorningPositionsTrays(t *testing.T) {
	d := dbtest.New(t)
	ps, err := roster.Positions(context.Background(), d, "morning")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 20 {
		t.Fatalf("got %d morning positions, want 20", len(ps))
	}

	// Written out from the SPEC table rather than computed.
	want := map[int][2]int{
		1: {1, 2}, 2: {1, 2},
		3: {1, 1}, 4: {1, 1}, 5: {1, 1},
		6: {2, 2}, 7: {2, 2}, 8: {2, 2}, 9: {2, 2},
		10: {1, 1},
	}
	seen := map[string]bool{}
	for i, p := range ps {
		w, ok := want[p.Number]
		if !ok {
			t.Errorf("%s: unexpected number %d", p.Code, p.Number)
			continue
		}
		if p.Bread != w[0] || p.Wine != w[1] {
			t.Errorf("%s: trays %dB/%dW, want %dB/%dW", p.Code, p.Bread, p.Wine, w[0], w[1])
		}
		if want := fmt.Sprintf("%s%d", p.Side, p.Number); p.Code != want {
			t.Errorf("code %q, want %q", p.Code, want)
		}
		seen[p.Code] = true

		// Display order: Lakeside 1–10, then Wayside 1–10.
		side, num := "L", i+1
		if i >= 10 {
			side, num = "W", i-9
		}
		if p.Side != side || p.Number != num {
			t.Errorf("position %d is %s, want %s%d", i, p.Code, side, num)
		}
	}
	if len(seen) != 20 {
		t.Errorf("got %d distinct codes, want 20", len(seen))
	}
}

func TestPositionByCode(t *testing.T) {
	d := dbtest.New(t)
	p, err := roster.PositionByCode(context.Background(), d, "W7")
	if err != nil {
		t.Fatal(err)
	}
	if p.SideName() != "Wayside" || p.Number != 7 || p.Bread != 2 || p.Wine != 2 {
		t.Errorf("W7 = %+v", p)
	}
	if _, err := roster.PositionByCode(context.Background(), d, "L11"); err == nil {
		t.Error("L11: want error")
	}
}
