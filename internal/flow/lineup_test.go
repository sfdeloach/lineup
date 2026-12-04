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
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// CRC-9, CRC-1: an eligible RE or deacon claims an open morning position
// from the lineup page, never offered it. It is his, confirmed; he leaves
// standby, its offers stop, and he is emailed his position.
func TestClaimFromLineup(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10") // vacant in the seed
	norris := f.officerID(t, "Deacon Norris")
	f.joinStandby(t, 1, "Deacon Norris")
	if err := f.inTx(t, func(tx *sql.Tx) error { _, err := offer.Open(ctx, tx, w10.ID, 0, now, false); return err }); err != nil {
		t.Fatal(err)
	}
	a, err := flow.ClaimFromLineup(ctx, f.d, w10.ID, norris, now)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != lineup.Confirmed || a.OfficerID != norris {
		t.Errorf("after claim: %+v", a)
	}
	if on, _ := standby.On(ctx, f.d, f.services[1].ID, norris); on {
		t.Error("still on standby after claiming")
	}
	if os, _ := offer.ForService(ctx, f.d, f.services[1].ID); len(os) != 1 || os[0].Status != offer.StatusFilled {
		t.Errorf("openings %+v, want one filled", os)
	}
	if got := len(f.items(t, notice.KindClaimed)); got != 1 {
		t.Errorf("%d claimed notices, want 1", got)
	}
	svc, _ := lineup.GetService(ctx, f.d, f.services[1].ID)
	oakley, _ := officer.ByName(ctx, f.d, "Deacon Oakley")
	if err := flow.CanClaim(ctx, f.d, svc, f.state(t, w10), oakley, now); !errors.Is(err, lineup.ErrFilled) {
		t.Errorf("filled: CanClaim = %v, want ErrFilled", err)
	}
}

// CRC-9 rules on the page: a draft, an evening position, a TE, a man
// unavailable or already serving, and after the deadline (REC-1) are all
// refused, and nothing changes.
func TestClaimFromLineupRules(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	w10 := f.at(t, 1, "W10")
	norris := f.officerID(t, "Deacon Norris")
	try := func(name string, at time.Time) error {
		_, err := flow.ClaimFromLineup(ctx, f.d, w10.ID, f.officerID(t, name), at)
		return err
	}
	if err := try("Deacon Norris", now); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("draft: err = %v, want ErrCannotClaim", err)
	}
	f.publishAll(t)
	f.d.Exec(`UPDATE services SET format = 'evening' WHERE id = ?`, f.services[1].ID)
	if err := try("Deacon Norris", now); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("evening: err = %v, want ErrCannotClaim", err)
	}
	if err := try("Elder Able", now); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("evening RE: err = %v, want ErrCannotClaim (offers only, CRC-4)", err)
	}
	f.d.Exec(`UPDATE services SET format = 'morning' WHERE id = ?`, f.services[1].ID)
	if err := try("Pastor Allen", now); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("TE: err = %v, want ErrCannotClaim", err)
	}
	if err := try("Elder Able", now); !errors.Is(err, lineup.ErrAlreadyServing) {
		t.Errorf("serving: err = %v, want ErrAlreadyServing", err)
	}
	if err := try("Deacon Norris", deadline); !errors.Is(err, lineup.ErrFrozen) {
		t.Errorf("at the deadline: err = %v, want ErrFrozen", err)
	}
	if _, err := unavail.Add(ctx, f.d, unavail.Entry{OfficerID: norris, From: "2027-01-03", To: "2027-01-03",
		Second: true}, "test", "2026-12-26", now); err != nil {
		t.Fatal(err)
	}
	if err := try("Deacon Norris", now); !errors.Is(err, unavail.ErrUnavailable) {
		t.Errorf("unavailable: err = %v, want ErrUnavailable", err)
	}
	if got := f.state(t, w10); got.State != lineup.Open {
		t.Errorf("after refusals: %+v, want open", got)
	}
	if n := len(f.items(t, notice.KindClaimed)); n != 0 {
		t.Errorf("%d claimed notices after refusals", n)
	}
}

// CRC-8: page claims and link claims at once: exactly one wins.
func TestSimultaneousPageClaims(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10")
	men := []string{"Deacon Norris", "Deacon Oakley", "Deacon Parker", "Deacon Quinn", "Deacon Reed", "Deacon Sawyer"}
	link := f.claimLink(t, w10, "Deacon Norris")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, filled := 0, 0
	start := make(chan struct{})
	for i, n := range men {
		id := f.officerID(t, n)
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			<-start
			var err error
			if i == 0 {
				_, err = flow.Apply(ctx, f.d, link, now)
			} else {
				_, err = flow.ClaimFromLineup(ctx, f.d, w10.ID, id, now)
			}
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
		}(i, id)
	}
	close(start)
	wg.Wait()
	if won != 1 || filled != len(men)-1 {
		t.Errorf("won %d, filled %d", won, filled)
	}
	if n := len(f.items(t, notice.KindClaimed)); n != 1 {
		t.Errorf("%d claimed notices, want 1", n)
	}
}

// NOT-13: a man who claims from the page, releases, and claims again is
// emailed each time: the send key is unique to each claim.
func TestPageReclaimEmailsAgain(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	w10 := f.at(t, 1, "W10")
	norris := f.officerID(t, "Deacon Norris")
	for i := 0; i < 2; i++ {
		if _, err := flow.ClaimFromLineup(ctx, f.d, w10.ID, norris, now); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		tok, err := token.New(ctx, f.d, w10.ID, norris, token.Release, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := flow.Apply(ctx, f.d, tok, now); err != nil {
			t.Fatalf("release %d: %v", i, err)
		}
	}
	if n := len(f.items(t, notice.KindClaimed)); n != 2 {
		t.Errorf("%d claimed notices, want 2", n)
	}
}

// STB-1, STB-2, STB-3, STB-5: standby from the page. Joining sends the
// confirmation and any current offer; withdrawing and joining again
// sends another confirmation; the cap holds; withdrawing stops at the
// start.
func TestStandbyFromLineup(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publishAll(t)
	svc := f.services[1]
	w10 := f.at(t, 1, "W10")
	if err := f.inTx(t, func(tx *sql.Tx) error { _, err := offer.Open(ctx, tx, w10.ID, 0, now, false); return err }); err != nil {
		t.Fatal(err)
	}
	norris := f.officerID(t, "Deacon Norris")
	if err := flow.JoinStandby(ctx, f.d, svc.ID, norris, now); err != nil {
		t.Fatal(err)
	}
	if err := flow.JoinStandby(ctx, f.d, svc.ID, norris, now); !errors.Is(err, standby.ErrAlready) {
		t.Errorf("again: err = %v, want ErrAlready", err)
	}
	offers := 0
	for _, it := range f.items(t, notice.KindOffer) {
		if it.To.ID == norris {
			offers++
		}
	}
	if offers != 1 {
		t.Errorf("%d offers to the new standby man, want 1 (STB-5)", offers)
	}
	if err := flow.WithdrawStandby(ctx, f.d, svc.ID, norris, now); err != nil {
		t.Fatal(err)
	}
	if err := flow.WithdrawStandby(ctx, f.d, svc.ID, norris, now); !errors.Is(err, standby.ErrNotOnList) {
		t.Errorf("withdraw again: err = %v, want ErrNotOnList", err)
	}
	if err := flow.JoinStandby(ctx, f.d, svc.ID, norris, now); err != nil {
		t.Fatal(err)
	}
	joined := 0
	for _, it := range f.items(t, notice.KindStandbyJoined) {
		if it.To.ID == norris {
			joined++
		}
	}
	if joined != 2 {
		t.Errorf("%d joined confirmations, want 2", joined)
	}
	for _, n := range []string{"Deacon Oakley", "Deacon Parker"} {
		if err := flow.JoinStandby(ctx, f.d, svc.ID, f.officerID(t, n), now); err != nil {
			t.Fatal(err)
		}
	}
	if err := flow.JoinStandby(ctx, f.d, svc.ID, f.officerID(t, "Deacon Quinn"), now); !errors.Is(err, standby.ErrFull) {
		t.Errorf("fourth: err = %v, want ErrFull (STB-3)", err)
	}
	if err := flow.JoinStandby(ctx, f.d, svc.ID, f.officerID(t, "Pastor Allen"), now); !errors.Is(err, standby.ErrIneligible) {
		t.Errorf("TE: err = %v, want ErrIneligible", err)
	}
	starts, _ := svc.StartsAt()
	if err := flow.WithdrawStandby(ctx, f.d, svc.ID, norris, starts); !errors.Is(err, standby.ErrClosed) {
		t.Errorf("at the start: err = %v, want ErrClosed", err)
	}
}
