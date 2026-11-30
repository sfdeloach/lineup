package standby_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
)

// The 2027-01-03 services start at 9:30 am Eastern; January is Team A,
// so Team B deacons are free to stand by.
var now = time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

type fx struct {
	d   *sql.DB
	svc lineup.Service
}

func fixture(t *testing.T) fx {
	t.Helper()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
	s, err := lineup.GetService(context.Background(), d, ss[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return fx{d, s}
}

func (f fx) id(t *testing.T, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func (f fx) join(t *testing.T, serviceID int64, name string, at time.Time) error {
	t.Helper()
	tx, err := f.d.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := standby.Join(context.Background(), tx, serviceID, f.id(t, name), at); err != nil {
		return err
	}
	return tx.Commit()
}

func names(t *testing.T, d *sql.DB, serviceID int64) []string {
	t.Helper()
	es, err := standby.List(context.Background(), d, serviceID)
	if err != nil {
		t.Fatal(err)
	}
	var ns []string
	for _, e := range es {
		ns = append(ns, e.Officer.Name)
	}
	return ns
}

// STB-1, STB-3, STB-6: volunteers join in order up to the cap of 3 for
// a morning service; a fourth is refused.
func TestJoinInOrderUpToCap(t *testing.T) {
	f := fixture(t)
	for i, n := range []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker"} {
		if err := f.join(t, f.svc.ID, n, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("join %s: %v", n, err)
		}
	}
	if err := f.join(t, f.svc.ID, "Deacon Quinn", now.Add(time.Hour)); !errors.Is(err, standby.ErrFull) {
		t.Errorf("fourth join: err = %v, want ErrFull", err)
	}
	got := names(t, f.d, f.svc.ID)
	want := []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("list = %v, want %v", got, want)
	}
	if standby.Cap("morning") != 3 || standby.Cap("evening") != 2 ||
		standby.Target("morning") != 2 || standby.Target("evening") != 1 {
		t.Error("caps or targets differ from STB-3 and STB-4")
	}
}

// STB-3: the cap holds when many men sign up at the same moment.
func TestCapHoldsUnderConcurrentJoins(t *testing.T) {
	f := fixture(t)
	men := []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker", "Deacon Quinn", "Deacon Reed", "Deacon Sawyer"}
	ids := make([]int64, len(men))
	for i, n := range men {
		ids[i] = f.id(t, n)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, full := 0, 0
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			tx, err := f.d.BeginTx(context.Background(), nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer tx.Rollback()
			err = standby.Join(context.Background(), tx, f.svc.ID, id, now)
			if err == nil {
				err = tx.Commit()
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, standby.ErrFull):
				full++
			default:
				t.Errorf("join: %v", err)
			}
		}(id)
	}
	wg.Wait()
	if ok != 3 || full != 3 {
		t.Errorf("joined %d, refused %d; want 3 and 3", ok, full)
	}
}

// STB-1, OFF-2, OFF-4: TEs, inactive men and men already serving can't
// stand by; nor can anyone twice, before publishing, or once it starts.
func TestJoinRefusals(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	if err := f.join(t, f.svc.ID, "Pastor Allen", now); !errors.Is(err, standby.ErrIneligible) {
		t.Errorf("TE: err = %v, want ErrIneligible", err)
	}
	if err := f.join(t, f.svc.ID, "Elder Able", now); !errors.Is(err, standby.ErrServing) {
		t.Errorf("serving RE: err = %v, want ErrServing", err)
	}
	if err := officer.SetActive(ctx, f.d, f.id(t, "Deacon Reed"), false); err != nil {
		t.Fatal(err)
	}
	if err := f.join(t, f.svc.ID, "Deacon Reed", now); !errors.Is(err, standby.ErrIneligible) {
		t.Errorf("inactive: err = %v, want ErrIneligible", err)
	}
	if err := f.join(t, f.svc.ID, "Deacon Norris", now); err != nil {
		t.Fatal(err)
	}
	if err := f.join(t, f.svc.ID, "Deacon Norris", now); !errors.Is(err, standby.ErrAlready) {
		t.Errorf("twice: err = %v, want ErrAlready", err)
	}
	starts, _ := f.svc.StartsAt()
	if err := f.join(t, f.svc.ID, "Deacon Oakley", starts); !errors.Is(err, standby.ErrClosed) {
		t.Errorf("at the start: err = %v, want ErrClosed", err)
	}
	if _, err := f.d.Exec(`UPDATE services SET status = 'draft' WHERE id = ?`, f.svc.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.join(t, f.svc.ID, "Deacon Oakley", now); !errors.Is(err, standby.ErrClosed) {
		t.Errorf("draft: err = %v, want ErrClosed", err)
	}

	// The database holds the same rules (0014).
	if _, err := f.d.Exec(`INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, 'x')`,
		f.svc.ID, f.id(t, "Pastor Brooks")); err == nil {
		t.Error("TE on morning standby accepted by the database")
	}
}

// STB-1: evening standby is for REs only.
func TestEveningIsREsOnly(t *testing.T) {
	f := fixture(t)
	res, err := f.d.Exec(`INSERT INTO services (date, format, service_no, deacon_team, status, start_time)
		VALUES ('2027-01-17', 'evening', 1, 'A', 'published', '18:00')`)
	if err != nil {
		t.Fatal(err)
	}
	eve, _ := res.LastInsertId()
	if err := f.join(t, eve, "Deacon Norris", now); !errors.Is(err, standby.ErrIneligible) {
		t.Errorf("deacon: err = %v, want ErrIneligible", err)
	}
	if err := f.join(t, eve, "Elder Able", now); err != nil {
		t.Errorf("RE: %v", err)
	}
	if err := f.join(t, eve, "Elder Archer", now); err != nil {
		t.Errorf("RE: %v", err)
	}
	if err := f.join(t, eve, "Elder Bishop", now); !errors.Is(err, standby.ErrFull) {
		t.Errorf("third evening volunteer: err = %v, want ErrFull", err)
	}
	if _, err := f.d.Exec(`INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, 'x')`,
		eve, f.id(t, "Deacon Oakley")); err == nil {
		t.Error("deacon on evening standby accepted by the database")
	}
}

// STB-2: a volunteer can withdraw, and then the place is free again.
func TestWithdraw(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	if err := f.join(t, f.svc.ID, "Deacon Norris", now); err != nil {
		t.Fatal(err)
	}
	if on, _ := standby.On(ctx, f.d, f.svc.ID, f.id(t, "Deacon Norris")); !on {
		t.Error("not on the list after joining")
	}
	if err := standby.Withdraw(ctx, f.d, f.svc.ID, f.id(t, "Deacon Norris")); err != nil {
		t.Fatal(err)
	}
	if err := standby.Withdraw(ctx, f.d, f.svc.ID, f.id(t, "Deacon Norris")); !errors.Is(err, standby.ErrNotOnList) {
		t.Errorf("second withdraw: err = %v, want ErrNotOnList", err)
	}
	if got := names(t, f.d, f.svc.ID); len(got) != 0 {
		t.Errorf("list after withdraw = %v", got)
	}
}
