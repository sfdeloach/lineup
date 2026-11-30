package standby_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/unavail"
)

// OFF-7: a man unavailable for a service can't stand by in it, but can
// in a service the entry doesn't cover.
func TestUnavailableCannotJoin(t *testing.T) {
	f := fixture(t)
	if _, err := unavail.Add(context.Background(), f.d, unavail.Entry{OfficerID: f.id(t, "Deacon Norris"),
		From: "2027-01-03", To: "2027-01-03", First: true}, "test", "2026-12-26", now); err != nil {
		t.Fatal(err)
	}
	if err := f.join(t, f.svc.ID, "Deacon Norris", now); !errors.Is(err, unavail.ErrUnavailable) {
		t.Errorf("1st service: err = %v, want ErrUnavailable", err)
	}
	if err := f.join(t, f.svc.ID+1, "Deacon Norris", now); err != nil {
		t.Errorf("2nd service: %v", err)
	}
}
