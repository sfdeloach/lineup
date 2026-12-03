package flow_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
)

// EVE-4 [S7], DAY-5: at the end of the service day the REs holding a
// position who were checked in move to the back; one who held a position
// but wasn't checked in keeps his place. The marks are deleted by the
// same sweep, after the rotation has counted them.
func TestEveningRotationCountsCheckIns(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	if _, err := enterEvening(t, d, evening.Entry{PreacherID: officerID(t, d, "Pastor Brooks"),
		TEs: []evening.TE{{ID: officerID(t, d, "Pastor Allen")}}}, eastern("2027-01-01 10:00")); err != nil {
		t.Fatal(err)
	}
	o := rotationOrder(t, d)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	tickFull(t, d, eastern("2027-01-07 09:00"))
	s := eveningService(t, d)
	m := byCode(t, d, s)
	picked := []int64{m["WT"].OfficerID, m["WS"].OfficerID, m["WC"].OfficerID, m["LC"].OfficerID, m["LS"].OfficerID}
	if !slices.Equal(picked, o[:5]) {
		t.Fatalf("picked %v, want %v", picked, o[:5])
	}
	// On the day the lead checks in four of the five; o[2] isn't here.
	at := eastern("2027-01-17 17:45")
	for _, id := range []int64{o[0], o[1], o[3], o[4]} {
		if err := checkin.Mark(ctx, d, s.ID, id, "officer:5", at); err != nil {
			t.Fatal(err)
		}
	}
	tickFull(t, d, eastern("2027-01-17 23:59"))
	if n := count(t, d, `SELECT count(*) FROM check_ins`); n != 4 {
		t.Fatalf("marks during the day = %d", n)
	}
	tickFull(t, d, eastern("2027-01-18 00:01"))
	want := append(append([]int64{o[2]}, o[5:]...), o[0], o[1], o[3], o[4])
	if got := rotationOrder(t, d); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if n := count(t, d, `SELECT count(*) FROM check_ins`); n != 0 {
		t.Errorf("marks after the day = %d, want 0 (DAY-5)", n)
	}
}
