package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// OFF-7: a man unavailable for the service can't claim a position in it.
func TestUnavailableCannotClaim(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10") // 2nd service
	norris := f.officerID(t, "Deacon Norris")
	if _, err := unavail.Add(ctx, f.d, unavail.Entry{OfficerID: norris, From: "2027-01-03", To: "2027-01-03",
		Second: true}, "test", "2026-12-26", now); err != nil {
		t.Fatal(err)
	}
	err := f.inTx(t, func(tx *sql.Tx) error {
		_, err := flow.Claim(ctx, tx, w10.ID, norris, 0, now)
		return err
	})
	if !errors.Is(err, unavail.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}
