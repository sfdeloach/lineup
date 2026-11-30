package roster_test

import (
	"context"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
)

// SPEC §1.4: six evening positions, transept, side and center on each
// side, named by spot and without trays.
func TestEveningPositions(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	ps, err := roster.Positions(ctx, d, "evening")
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ code, name string }{
		{"LT", "Lakeside transept"}, {"LS", "Lakeside side"}, {"LC", "Lakeside center"},
		{"WT", "Wayside transept"}, {"WS", "Wayside side"}, {"WC", "Wayside center"},
	}
	if len(ps) != len(want) {
		t.Fatalf("got %d evening positions, want %d", len(ps), len(want))
	}
	for i, p := range ps {
		if p.Code != want[i].code || p.Name() != want[i].name || p.HasTrays() {
			t.Errorf("position %d = %s %q trays=%v, want %s %q no trays", i, p.Code, p.Name(), p.HasTrays(), want[i].code, want[i].name)
		}
	}
	m, err := roster.PositionByCode(ctx, d, "W7")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name() != "Wayside 7" || !m.HasTrays() {
		t.Errorf("W7 = %q trays=%v", m.Name(), m.HasTrays())
	}
}

// OFF-4, EVE-2: a TE is never placed in a morning position or on
// Wayside in the evening; Lakeside evening is allowed.
func TestTEOnlyEveningLakeside(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	te := mk(t, d, "Pastor Allen", officer.TE, "")
	res, err := d.ExecContext(ctx, `INSERT INTO services (date, start_time, format, service_no, deacon_team)
		VALUES ('2027-01-17', '18:00', 'evening', 1, 'A')`)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	place := func(code string) error {
		_, err := d.ExecContext(ctx, `INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
			SELECT ?, id, ?, 'confirmed', 'test' FROM positions WHERE code = ?`, sid, te, code)
		return err
	}
	if err := place("L1"); err == nil {
		t.Error("TE in a morning position: want error")
	}
	if err := place("WT"); err == nil {
		t.Error("TE on Wayside: want error")
	}
	if err := place("LT"); err != nil {
		t.Errorf("TE on Lakeside transept: %v", err)
	}
	// Moving him by update is refused too.
	if _, err := d.ExecContext(ctx, `UPDATE assignments SET position_id = (SELECT id FROM positions WHERE code = 'WC')
		WHERE service_id = ?`, sid); err == nil {
		t.Error("TE moved to Wayside: want error")
	}
}
