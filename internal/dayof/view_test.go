package dayof_test

import (
	"context"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/person"
)

func eastern(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, lineup.Zone)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// DAY-2 [S7]: the view opens at the deadline (Friday 5 pm for a Sunday)
// and closes at midnight at the end of the service day.
func TestWindow(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	ss, err := lineup.GenerateMorning(ctx, d, mustDate(t, "2027-01-03"), lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	phase := func(at string) dayof.Phase {
		t.Helper()
		s, err := lineup.GetService(ctx, d, ss[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		p, opens, err := dayof.Window(ctx, d, s, eastern(t, at))
		if err != nil {
			t.Fatal(err)
		}
		if !opens.Equal(eastern(t, "2027-01-01 17:00")) {
			t.Errorf("opens = %v", opens)
		}
		return p
	}
	// A draft isn't open, even on the day.
	if got := phase("2027-01-03 09:00"); got != dayof.Before {
		t.Errorf("draft on the day = %v", got)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[string]dayof.Phase{
		"2027-01-01 16:59": dayof.Before,
		"2027-01-01 17:00": dayof.Open, // the deadline, even before the freeze job runs
		"2027-01-02 23:59": dayof.Open,
		"2027-01-03 00:00": dayof.Day,
		"2027-01-03 12:00": dayof.Day, // after the service starts
		"2027-01-03 23:59": dayof.Day,
		"2027-01-04 00:00": dayof.Closed,
	} {
		if got := phase(at); got != want {
			t.Errorf("%s: phase = %v, want %v", at, got, want)
		}
	}
	// Frozen early (catch-up rules aside) counts as open.
	if _, err := d.Exec(`UPDATE services SET frozen_at = '2026-12-31T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if got := phase("2026-12-31 12:00"); got != dayof.Open {
		t.Errorf("frozen: phase = %v", got)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'cancelled'`); err != nil {
		t.Fatal(err)
	}
	if got := phase("2027-01-03 09:00"); got != dayof.Closed {
		t.Errorf("cancelled: phase = %v", got)
	}
}

// DAY-1: Leads and LeadsOf follow the effective lead, per service: the
// 9:30 lead doesn't lead the 11:00.
func TestLeadsOf(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	ss, err := lineup.GenerateMorning(ctx, d, mustDate(t, "2027-01-03"), lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	able := byName(t, ctx, d, "Elder Able")
	archer := byName(t, ctx, d, "Elder Archer")
	if err := dayof.SetDefault(ctx, d, able.ID); err != nil {
		t.Fatal(err)
	}
	if err := dayof.SetForService(ctx, d, ss[1].ID, archer.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := dayof.LeadsOf(ctx, d, able.ID, "2027-01-01"); len(got) != 0 {
		t.Errorf("drafts listed: %v", got)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  int64
		want []int64
	}{{able.ID, []int64{ss[0].ID}}, {archer.ID, []int64{ss[1].ID}}} {
		got, err := dayof.LeadsOf(ctx, d, c.who, "2027-01-03")
		if err != nil || len(got) != len(c.want) || got[0].ID != c.want[0] {
			t.Errorf("LeadsOf(%d) = %v %v, want %v", c.who, got, err, c.want)
		}
	}
	if got, _ := dayof.LeadsOf(ctx, d, able.ID, "2027-01-04"); len(got) != 0 {
		t.Errorf("past services listed: %v", got)
	}
	if ok, _ := dayof.Leads(ctx, d, person.OfficerRef(able.ID), ss[1].ID); ok {
		t.Error("the 9:30 lead leads the 11:00")
	}
	if ok, _ := dayof.Leads(ctx, d, person.StaffRef(able.ID), ss[0].ID); ok {
		t.Error("a staff ref with the same ID leads")
	}
}
