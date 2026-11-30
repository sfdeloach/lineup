package offer_test

import (
	"context"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/unavail"
)

// OFF-7: a man unavailable for the service is offered nothing, in any
// tier, standby included.
func TestUnavailableNotOffered(t *testing.T) {
	f := fixture(t)
	f.join(t, "Deacon Norris", now.Add(-time.Hour))
	f.join(t, "Deacon Oakley", now.Add(-time.Hour))
	for _, name := range []string{"Deacon Oakley", "Deacon Grant"} { // standby; on-duty Team A
		if _, err := unavail.Add(context.Background(), f.d, unavail.Entry{OfficerID: f.officer(t, name).ID,
			From: "2027-01-03", To: "2027-01-03", First: true}, "test", "2026-12-26", now); err != nil {
			t.Fatal(err)
		}
	}
	a := f.release(t)
	o := f.open(t, a, now, false)
	f.sweep(t, now.Add(24*time.Hour))
	got := f.offered(t, o.ID)
	if len(got[1]) != 1 || got[1][0].Name != "Deacon Norris" {
		t.Errorf("standby tier went to %v", got[1])
	}
	if len(got[2]) == 0 {
		t.Fatal("tier 2 went to nobody")
	}
	for _, x := range got[2] {
		if x.Name == "Deacon Grant" {
			t.Error("unavailable Deacon Grant was offered it")
		}
	}
}
