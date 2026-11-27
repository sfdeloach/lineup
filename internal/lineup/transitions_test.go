package lineup_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
)

// inTx runs f in a write transaction and commits if it succeeds.
func inTx(t *testing.T, d *sql.DB, f func(tx *sql.Tx) error) error {
	t.Helper()
	tx, err := d.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// at returns the assignment at a position code in a service.
func at(t *testing.T, d *sql.DB, s lineup.Service, code string) lineup.Assignment {
	t.Helper()
	for _, a := range assignments(t, d, s) {
		if a.Position.Code == code {
			return a
		}
	}
	t.Fatalf("no %s in service %d", code, s.ServiceNo)
	return lineup.Assignment{}
}

func confirm(t *testing.T, d *sql.DB, a lineup.Assignment, officerID int64) (lineup.Assignment, error) {
	var got lineup.Assignment
	err := inTx(t, d, func(tx *sql.Tx) error {
		var err error
		got, err = lineup.Confirm(context.Background(), tx, a.ID, officerID, lineup.OfficerActor(officerID))
		return err
	})
	return got, err
}

func release(t *testing.T, d *sql.DB, a lineup.Assignment, officerID int64) (lineup.Assignment, error) {
	var got lineup.Assignment
	err := inTx(t, d, func(tx *sql.Tx) error {
		var err error
		got, err = lineup.Release(context.Background(), tx, a.ID, officerID, lineup.OfficerActor(officerID))
		return err
	})
	return got, err
}

// CRC-1: assigned → confirmed → open, each recorded with who and when.
func TestConfirmThenRelease(t *testing.T) {
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")
	a := at(t, d, ss[0], "L1")

	got, err := confirm(t, d, a, a.OfficerID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != lineup.Confirmed || got.OfficerID != a.OfficerID || got.UpdatedBy != lineup.OfficerActor(a.OfficerID) {
		t.Errorf("after confirm: %+v", got)
	}

	got, err = release(t, d, a, a.OfficerID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != lineup.Open || got.OfficerID != 0 {
		t.Errorf("after release: %+v", got)
	}

	rows, err := d.Query(`SELECT coalesce(from_state, ''), to_state, coalesce(officer_id, 0), actor
		FROM assignment_events WHERE assignment_id = ? ORDER BY id`, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type ev struct {
		from, to string
		officer  int64
		actor    string
	}
	var evs []ev
	for rows.Next() {
		var e ev
		rows.Scan(&e.from, &e.to, &e.officer, &e.actor)
		evs = append(evs, e)
	}
	me := lineup.OfficerActor(a.OfficerID)
	want := []ev{
		{"", "assigned", a.OfficerID, "system"},
		{"assigned", "confirmed", a.OfficerID, me},
		{"confirmed", "open", a.OfficerID, me},
	}
	if len(evs) != len(want) {
		t.Fatalf("events %+v, want %+v", evs, want)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], want[i])
		}
	}
}

// A man may release without confirming first.
func TestReleaseUnconfirmed(t *testing.T) {
	d := seeded(t)
	a := at(t, d, generate(t, d, "2027-01-03")[1], "W7")
	got, err := release(t, d, a, a.OfficerID)
	if err != nil || got.State != lineup.Open {
		t.Fatalf("release: %+v, %v", got, err)
	}
}

func TestInvalidTransitions(t *testing.T) {
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")
	l1, w7 := at(t, d, ss[0], "L1"), at(t, d, ss[0], "W7")

	// Acting on another man's position.
	if _, err := confirm(t, d, l1, w7.OfficerID); !errors.Is(err, lineup.ErrNotHolder) {
		t.Errorf("confirm another's position: err = %v, want ErrNotHolder", err)
	}
	if _, err := release(t, d, l1, w7.OfficerID); !errors.Is(err, lineup.ErrNotHolder) {
		t.Errorf("release another's position: err = %v, want ErrNotHolder", err)
	}

	// Confirming twice.
	if _, err := confirm(t, d, l1, l1.OfficerID); err != nil {
		t.Fatal(err)
	}
	if _, err := confirm(t, d, l1, l1.OfficerID); !errors.Is(err, lineup.ErrBadState) {
		t.Errorf("second confirm: err = %v, want ErrBadState", err)
	}

	// Once released, the position is no longer his: he can't release or
	// confirm it again.
	if _, err := release(t, d, l1, l1.OfficerID); err != nil {
		t.Fatal(err)
	}
	if _, err := release(t, d, l1, l1.OfficerID); !errors.Is(err, lineup.ErrNotHolder) {
		t.Errorf("second release: err = %v, want ErrNotHolder", err)
	}
	if _, err := confirm(t, d, l1, l1.OfficerID); !errors.Is(err, lineup.ErrNotHolder) {
		t.Errorf("confirm after release: err = %v, want ErrNotHolder", err)
	}

	// Unknown assignment.
	if _, err := confirm(t, d, lineup.Assignment{ID: 9999}, 1); !errors.Is(err, lineup.ErrNotFound) {
		t.Errorf("unknown assignment: err = %v, want ErrNotFound", err)
	}
}

func TestCancelledServiceRefusesChanges(t *testing.T) {
	d := seeded(t)
	ss := generate(t, d, "2027-01-03")
	a := at(t, d, ss[0], "L2")
	if _, err := d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, ss[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := confirm(t, d, a, a.OfficerID); !errors.Is(err, lineup.ErrServiceCancelled) {
		t.Errorf("confirm: err = %v, want ErrServiceCancelled", err)
	}
	if _, err := release(t, d, a, a.OfficerID); !errors.Is(err, lineup.ErrServiceCancelled) {
		t.Errorf("release: err = %v, want ErrServiceCancelled", err)
	}
}

// A failed change inside a transaction leaves nothing behind.
func TestTransitionRollsBack(t *testing.T) {
	d := seeded(t)
	a := at(t, d, generate(t, d, "2027-01-03")[0], "L3")
	err := inTx(t, d, func(tx *sql.Tx) error {
		if _, err := lineup.Confirm(context.Background(), tx, a.ID, a.OfficerID, "test"); err != nil {
			return err
		}
		return errors.New("later step failed")
	})
	if err == nil {
		t.Fatal("want error")
	}
	got, _ := lineup.GetAssignment(context.Background(), d, a.ID)
	if got.State != lineup.Assigned {
		t.Errorf("state %s after rollback, want assigned", got.State)
	}
}

// CAL-7: start times are Eastern, and stay right across DST changes.
func TestStartsAtEastern(t *testing.T) {
	d := seeded(t)
	jan := generate(t, d, "2027-01-03")
	jul := generate(t, d, "2027-07-04")
	cases := []struct {
		s    lineup.Service
		want string
	}{
		{jan[0], "2027-01-03T14:30:00Z"}, // 9:30 EST = UTC-5
		{jan[1], "2027-01-03T16:00:00Z"}, // 11:00 EST
		{jul[0], "2027-07-04T13:30:00Z"}, // 9:30 EDT = UTC-4
		{jul[1], "2027-07-04T15:00:00Z"},
	}
	for _, c := range cases {
		got, err := c.s.StartsAt()
		if err != nil {
			t.Fatal(err)
		}
		if g := got.UTC().Format(time.RFC3339); g != c.want {
			t.Errorf("%s service %d starts %s, want %s", c.s.Date, c.s.ServiceNo, g, c.want)
		}
	}
	stored, err := lineup.GetService(context.Background(), d, jan[0].ID)
	if err != nil || stored.StartTime != "09:30" {
		t.Errorf("stored start time %q, %v", stored.StartTime, err)
	}
}
