package lineup_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/unavail"
)

const occ = "2027-01-evening"

func id(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func enter(t *testing.T, d *sql.DB, e evening.Entry) {
	t.Helper()
	e.Occasion = occ
	if _, err := evening.Save(context.Background(), d, e, "admin-ui", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func generateEvening(t *testing.T, d *sql.DB) (lineup.Service, lineup.EveningFill) {
	t.Helper()
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s, f, err := lineup.GenerateEveningTx(ctx, tx, time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC), "18:00", occ)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func order(t *testing.T, d *sql.DB) []int64 {
	t.Helper()
	ms, err := rotation.Order(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return rotation.IDs(ms)
}

// CAL-1, GEN-5: with nothing entered, the evening draft is generated
// with every position open.
func TestEveningNotEntered(t *testing.T) {
	d := seeded(t)
	s, f := generateEvening(t, d)
	if s.Format != "evening" || s.ServiceNo != 1 || s.DeaconTeam != "A" || s.Occasion != occ || f.Entered {
		t.Errorf("service = %+v, fill = %+v", s, f)
	}
	as := assignments(t, d, s)
	if len(as) != 6 {
		t.Fatalf("%d positions, want 6", len(as))
	}
	for _, a := range as {
		if a.State != lineup.Open {
			t.Errorf("%s = %s, want open", a.Position.Code, a.State)
		}
	}
	// A second evening service on the date is refused.
	ctx := context.Background()
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, _, err := lineup.GenerateEveningTx(ctx, tx, time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC), "18:00", ""); !errors.Is(err, lineup.ErrServiceExists) {
		t.Errorf("second evening: %v, want ErrServiceExists", err)
	}
}

// EVE-2, EVE-3: TEs take Lakeside from the transept, confirmed; REs are
// the first available in the order, Wayside first; an unavailable RE is
// skipped and keeps his place.
func TestEveningEntered(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	allen, brooks, carter := id(t, d, "Pastor Allen"), id(t, d, "Pastor Brooks"), id(t, d, "Pastor Carter")
	enter(t, d, evening.Entry{PreacherID: brooks, TEs: []evening.TE{{ID: allen}, {ID: brooks}, {ID: carter}}})
	before := order(t, d)
	if _, err := unavail.Add(ctx, d, unavail.Entry{OfficerID: before[1], From: "2027-01-17", To: "2027-01-17", Evening: true},
		"test", "2027-01-01", time.Now()); err != nil {
		t.Fatal(err)
	}
	s, f := generateEvening(t, d)
	want := map[string]struct {
		who   int64
		state string
	}{
		"LT": {allen, lineup.Confirmed}, "LS": {carter, lineup.Confirmed},
		"WT": {before[0], lineup.Assigned}, "WS": {before[2], lineup.Assigned},
		"WC": {before[3], lineup.Assigned}, "LC": {before[4], lineup.Assigned},
	}
	for _, a := range assignments(t, d, s) {
		w := want[a.Position.Code]
		if a.OfficerID != w.who || a.State != w.state {
			t.Errorf("%s = %d %s, want %d %s", a.Position.Code, a.OfficerID, a.State, w.who, w.state)
		}
		if a.Position.Code == "LT" && a.UpdatedBy != "admin-ui" {
			t.Errorf("TE placed by %q, want the entry's admin-ui", a.UpdatedBy)
		}
	}
	if len(f.Picked) != 4 || f.Short != 0 || len(f.Extra) != 0 {
		t.Errorf("fill = %+v", f)
	}
	// Picking changes nothing in the order: the skipped man is still second.
	if got := order(t, d); got[1] != before[1] {
		t.Errorf("order changed by generating: %v", got)
	}
}

// EVE-9 (part 1): with four TEs present and a guest preaching, three are
// placed and the fourth is reported; too few REs leave spots open.
func TestEveningExtraTEAndShortfall(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	var tes []evening.TE
	for _, n := range []string{"Pastor Allen", "Pastor Brooks", "Pastor Carter", "Pastor Dixon"} {
		tes = append(tes, evening.TE{ID: id(t, d, n)})
	}
	enter(t, d, evening.Entry{Guest: true, TEs: tes})
	// All but two REs away.
	for _, re := range order(t, d)[2:] {
		if _, err := unavail.Add(ctx, d, unavail.Entry{OfficerID: re, From: "2027-01-17", To: "2027-01-17", Evening: true},
			"test", "2027-01-01", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s, f := generateEvening(t, d)
	if len(f.TEs) != 3 || len(f.Extra) != 1 || f.Extra[0].Name != "Pastor Dixon" {
		t.Errorf("TEs = %v, extra = %v", f.TEs, f.Extra)
	}
	if len(f.Picked) != 2 || f.Short != 1 {
		t.Errorf("picked %v, short %d; want 2 and 1", f.Picked, f.Short)
	}
	if a := holder(t, d, s, "WC"); a.State != lineup.Open {
		t.Errorf("WC = %s, want open", a.State)
	}
}

// EVE-3: a draft is picked again from the order as it now stands.
func TestRepickEvening(t *testing.T) {
	ctx := context.Background()
	d := seeded(t)
	enter(t, d, evening.Entry{Guest: true})
	s, _ := generateEvening(t, d)
	o := order(t, d)
	// Move the first man to the back.
	places := map[int64]string{}
	for i, x := range o {
		places[x] = itoa(i + 1)
	}
	places[o[0]] = itoa(len(o))
	if _, _, err := rotation.SetOrder(ctx, d, places); err != nil {
		t.Fatal(err)
	}
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	f, err := lineup.RepickEvening(ctx, tx, s.ID, "admin-ui")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if f.Picked[0] != o[1] || holder(t, d, s, "WT").OfficerID != o[1] {
		t.Errorf("after repick WT = %d, want %d", holder(t, d, s, "WT").OfficerID, o[1])
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}
