package evening_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/officer"
)

var now = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func te(id int64, name string) evening.TE { return evening.TE{ID: id, Name: name} }

// EVE-2: the TEs present, other than the preacher, fill Lakeside up to 3
// (transept, side, center); the rest of Lakeside and all of Wayside go to
// REs. Every case from 0 to 4 TEs present, with a TE or guest preacher.
func TestServingAndSpots(t *testing.T) {
	a, b, c, d := te(1, "Pastor Allen"), te(2, "Pastor Brooks"), te(3, "Pastor Carter"), te(4, "Pastor Dixon")
	cases := []struct {
		name    string
		e       evening.Entry
		placed  []evening.TE
		extra   []evening.TE
		teCodes []string
		reCodes []string
	}{
		{"0 TEs, guest", evening.Entry{Guest: true}, nil, nil,
			[]string{}, []string{"WT", "WS", "WC", "LC", "LS", "LT"}},
		{"1 TE, the preacher", evening.Entry{PreacherID: 1, TEs: []evening.TE{a}}, nil, nil,
			[]string{}, []string{"WT", "WS", "WC", "LC", "LS", "LT"}},
		{"1 TE, guest", evening.Entry{Guest: true, TEs: []evening.TE{a}}, []evening.TE{a}, nil,
			[]string{"LT"}, []string{"WT", "WS", "WC", "LC", "LS"}},
		{"2 TEs, one preaching", evening.Entry{PreacherID: 2, TEs: []evening.TE{a, b}}, []evening.TE{a}, nil,
			[]string{"LT"}, []string{"WT", "WS", "WC", "LC", "LS"}},
		{"2 TEs, guest", evening.Entry{Guest: true, TEs: []evening.TE{a, b}}, []evening.TE{a, b}, nil,
			[]string{"LT", "LS"}, []string{"WT", "WS", "WC", "LC"}},
		{"3 TEs, one preaching", evening.Entry{PreacherID: 1, TEs: []evening.TE{a, b, c}}, []evening.TE{b, c}, nil,
			[]string{"LT", "LS"}, []string{"WT", "WS", "WC", "LC"}},
		{"3 TEs, guest", evening.Entry{Guest: true, TEs: []evening.TE{a, b, c}}, []evening.TE{a, b, c}, nil,
			[]string{"LT", "LS", "LC"}, []string{"WT", "WS", "WC"}},
		{"4 TEs, one preaching", evening.Entry{PreacherID: 4, TEs: []evening.TE{a, b, c, d}}, []evening.TE{a, b, c}, nil,
			[]string{"LT", "LS", "LC"}, []string{"WT", "WS", "WC"}},
		{"4 TEs, guest", evening.Entry{Guest: true, TEs: []evening.TE{a, b, c, d}}, []evening.TE{a, b, c}, []evening.TE{d},
			[]string{"LT", "LS", "LC"}, []string{"WT", "WS", "WC"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			placed, extra := tc.e.Serving()
			if !slices.Equal(placed, tc.placed) || !slices.Equal(extra, tc.extra) {
				t.Errorf("Serving = %v, %v; want %v, %v", placed, extra, tc.placed, tc.extra)
			}
			teCodes, reCodes := evening.Spots(len(placed))
			if !slices.Equal(teCodes, tc.teCodes) || !slices.Equal(reCodes, tc.reCodes) {
				t.Errorf("Spots(%d) = %v, %v; want %v, %v", len(placed), teCodes, reCodes, tc.teCodes, tc.reCodes)
			}
			if len(teCodes)+len(reCodes) != 6 {
				t.Errorf("spots cover %d positions, want 6", len(teCodes)+len(reCodes))
			}
		})
	}
}

func mk(t *testing.T, ctx context.Context, d officer.Querier, name string, office officer.Office) int64 {
	t.Helper()
	team := ""
	if office == officer.Deacon {
		team = "A"
	}
	o, err := officer.Create(ctx, d, officer.Officer{Name: name, Office: office, Team: team, Active: true,
		Email: slugEmail(name)})
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func slugEmail(name string) string {
	b := []byte{}
	for _, r := range name {
		if r == ' ' {
			b = append(b, '.')
		} else if r >= 'A' && r <= 'Z' {
			b = append(b, byte(r+32))
		} else {
			b = append(b, byte(r))
		}
	}
	return string(b) + "@example.org"
}

// EVE-1: the entry is saved, read back and replaced; GEN-5 counts it as
// entered once saved, even with no TEs present.
func TestSaveGetReplace(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	allen := mk(t, ctx, d, "Pastor Allen", officer.TE)
	brooks := mk(t, ctx, d, "Pastor Brooks", officer.TE)
	const occ = "2027-01-evening"

	if _, err := evening.Get(ctx, d, occ); !errors.Is(err, evening.ErrNotEntered) {
		t.Fatalf("Get before entry: %v, want ErrNotEntered", err)
	}
	if ok, _ := evening.Entered(ctx, d, occ); ok {
		t.Error("entered before saving")
	}
	e, err := evening.Save(ctx, d, evening.Entry{Occasion: occ, Guest: true}, "admin-ui", now)
	if err != nil {
		t.Fatal(err)
	}
	if !e.Guest || len(e.TEs) != 0 || e.Preacher() != "a guest preacher" {
		t.Errorf("guest entry = %+v", e)
	}
	if ok, _ := evening.Entered(ctx, d, occ); !ok {
		t.Error("not entered after saving with no TEs")
	}
	e, err = evening.Save(ctx, d, evening.Entry{Occasion: occ, PreacherID: brooks,
		TEs: []evening.TE{{ID: brooks}, {ID: allen}}}, "admin-ui", now)
	if err != nil {
		t.Fatal(err)
	}
	if e.Guest || e.Preacher() != "Pastor Brooks" || len(e.TEs) != 2 || e.TEs[0].Name != "Pastor Allen" {
		t.Errorf("replaced entry = %+v", e)
	}
	placed, _ := e.Serving()
	if len(placed) != 1 || placed[0].ID != allen {
		t.Errorf("serving = %v, want Allen only", placed)
	}
}

// EVE-1: only active TEs can preach or be present.
func TestCheckRefuses(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	allen := mk(t, ctx, d, "Pastor Allen", officer.TE)
	able := mk(t, ctx, d, "Elder Able", officer.RE)
	gone := mk(t, ctx, d, "Pastor Gone", officer.TE)
	if err := officer.SetActive(ctx, d, gone, false); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		e     evening.Entry
		field string
	}{
		{"no preacher", evening.Entry{}, "preacher"},
		{"both", evening.Entry{Guest: true, PreacherID: allen}, "preacher"},
		{"RE preaching", evening.Entry{PreacherID: able}, "preacher"},
		{"inactive preacher", evening.Entry{PreacherID: gone}, "preacher"},
		{"RE present", evening.Entry{Guest: true, TEs: []evening.TE{{ID: able}}}, "tes"},
		{"inactive present", evening.Entry{Guest: true, TEs: []evening.TE{{ID: gone}}}, "tes"},
	}
	for _, tc := range cases {
		tc.e.Occasion = "2027-01-evening"
		_, err := evening.Save(ctx, d, tc.e, "admin-ui", now)
		var ce *check.Error
		if !errors.As(err, &ce) || ce.Problems[tc.field] == "" {
			t.Errorf("%s: err = %v, want a problem with %q", tc.name, err, tc.field)
		}
	}
	// The database refuses too.
	if _, err := d.ExecContext(ctx, `INSERT INTO evening_entries (occasion, preacher_id, guest, entered_at, entered_by)
		VALUES ('x', ?, 0, 'now', 'test')`, able); err == nil {
		t.Error("RE as preacher in the database: want error")
	}
}

func TestNames(t *testing.T) {
	for _, tc := range []struct {
		ts   []evening.TE
		want string
	}{
		{nil, "none"},
		{[]evening.TE{te(1, "A")}, "A"},
		{[]evening.TE{te(1, "A"), te(2, "B"), te(3, "C")}, "A, B and C"},
	} {
		if got := evening.Names(tc.ts); got != tc.want {
			t.Errorf("Names = %q, want %q", got, tc.want)
		}
	}
}
