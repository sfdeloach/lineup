package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) publishAll(t *testing.T) {
	t.Helper()
	if _, err := f.d.Exec(`UPDATE services SET status = 'published'`); err != nil {
		t.Fatal(err)
	}
}

func (f fx) officerID(t *testing.T, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

// claimLink issues a claim link for an open position to an officer.
func (f fx) claimLink(t *testing.T, a lineup.Assignment, name string) string {
	t.Helper()
	s, err := token.New(context.Background(), f.d, a.ID, f.officerID(t, name), token.Claim, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fx) inTx(t *testing.T, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := f.d.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// CRC-1, CRC-8: claiming takes the open position, confirmed; he leaves
// standby, the opening is filled, and he gets his position with a
// release link.
func TestClaimByLink(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10") // vacant in the seed
	norris := f.officerID(t, "Deacon Norris")
	if err := f.inTx(t, func(tx *sql.Tx) error { return standby.Join(ctx, tx, f.services[1].ID, norris, now) }); err != nil {
		t.Fatal(err)
	}
	var op offer.Opening
	if err := f.inTx(t, func(tx *sql.Tx) error {
		var err error
		op, err = offer.Open(ctx, tx, w10.ID, 0, now, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v, err := flow.Apply(ctx, f.d, f.claimLink(t, w10, "Deacon Norris"), now)
	if err != nil {
		t.Fatal(err)
	}
	if v.Assignment.State != lineup.Confirmed || v.Assignment.OfficerID != norris {
		t.Errorf("after claim: %+v", v.Assignment)
	}
	if on, _ := standby.On(ctx, f.d, f.services[1].ID, norris); on {
		t.Error("still on standby after claiming")
	}
	os, _ := offer.ForService(ctx, f.d, f.services[1].ID)
	if len(os) != 1 || os[0].ID != op.ID || os[0].Status != offer.StatusFilled {
		t.Errorf("openings %+v, want filled", os)
	}
	its, _ := outbox.List(ctx, f.d)
	claimed := 0
	for _, it := range its {
		if it.Kind == notice.KindClaimed && it.To.ID == norris {
			claimed++
		}
	}
	if claimed != 1 {
		t.Errorf("%d claimed notices, want 1", claimed)
	}
}

// CRC-8: of many simultaneous claims exactly one wins; every other
// claimer gets "filled" and his link stays unused.
func TestSimultaneousClaims(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10")
	men := []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker", "Deacon Quinn", "Deacon Reed", "Deacon Sawyer"}
	links := make([]string, len(men))
	for i, n := range men {
		links[i] = f.claimLink(t, w10, n)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, filled := 0, 0
	start := make(chan struct{})
	for _, l := range links {
		wg.Add(1)
		go func(l string) {
			defer wg.Done()
			<-start
			_, err := flow.Apply(ctx, f.d, l, now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, lineup.ErrFilled):
				filled++
			default:
				t.Errorf("claim: %v", err)
			}
		}(l)
	}
	close(start)
	wg.Wait()
	if won != 1 || filled != len(men)-1 {
		t.Errorf("won %d, filled %d", won, filled)
	}
	unused := 0
	for _, l := range links {
		if _, err := token.Lookup(ctx, f.d, l, now); err == nil {
			unused++
		}
	}
	if unused != len(men)-1 {
		t.Errorf("%d links unused, want %d", unused, len(men)-1)
	}
}

// CRC-9: an eligible officer may claim without having been offered.
// OFF-4, CRC-4: a TE can't take a morning position; a man already
// serving can't take a second; claims stop at the deadline (REC-1).
func TestClaimRules(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10")
	claim := func(name string, at time.Time) error {
		return f.inTx(t, func(tx *sql.Tx) error {
			_, err := flow.Claim(ctx, tx, w10.ID, f.officerID(t, name), 0, at)
			return err
		})
	}
	if err := claim("Pastor Allen", now); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("TE: err = %v, want ErrCannotClaim", err)
	}
	if err := claim("Elder Able", now); !errors.Is(err, lineup.ErrAlreadyServing) {
		t.Errorf("serving: err = %v, want ErrAlreadyServing", err)
	}
	deadline := time.Date(2027, 1, 1, 17, 0, 0, 0, lineup.Zone)
	if err := claim("Deacon Norris", deadline); !errors.Is(err, lineup.ErrFrozen) {
		t.Errorf("at the deadline: err = %v, want ErrFrozen", err)
	}
	if err := claim("Deacon Norris", now); err != nil { // never offered it
		t.Errorf("unoffered eligible deacon: %v", err)
	}
	if err := claim("Deacon Oakley", now); !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("second claim: err = %v, want ErrFilled", err)
	}
}
