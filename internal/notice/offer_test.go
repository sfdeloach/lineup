package notice_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/token"
)

// CRC-3, NOT-4, ACC-5: an offer gives the open position with one claim
// link, valid until the deadline.
func TestComposerOffer(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	w10 := f.at(t, 1, "W10") // vacant in the seed: open
	norris := f.officerID(t, "Deacon Norris")
	if _, err := notice.EnqueueOffer(ctx, f.d, 7, w10.ID, norris, now); err != nil {
		t.Fatal(err)
	}
	it := f.item(t, "offer:7:"+itoa(norris))
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "offer.subject", m.Subject+"\n")
	golden(t, "offer.txt", masked(m.Text))
	golden(t, "offer.html", masked(m.HTML))
	noContacts(t, m)
	ls := linkRE(m.Text)
	if len(ls) != 1 {
		t.Fatalf("links = %v", ls)
	}
	if tok := f.tokenFor(t, ls[0]); tok.Action != token.Claim || tok.AssignmentID != w10.ID || tok.OfficerID != norris ||
		!tok.ExpiresAt.Equal(deadline) {
		t.Errorf("claim token = %+v, want expiry at the deadline %v", tok, deadline)
	}
}

// CRC-8, REC-1: an offer isn't sent once the position is filled, the
// lineup frozen or the deadline past, or the man is serving.
func TestComposerOfferSkips(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	w10 := f.at(t, 1, "W10")
	able := f.officerID(t, "Elder Able") // serves both services
	norris := f.officerID(t, "Deacon Norris")
	for _, id := range []int64{able, norris} {
		if _, err := notice.EnqueueOffer(ctx, f.d, 7, w10.ID, id, now); err != nil {
			t.Fatal(err)
		}
	}
	skip := func(what string, it outbox.Item, at time.Time) {
		t.Helper()
		if _, err := f.render(t, it, at); !errors.Is(err, outbox.ErrSkip) {
			t.Errorf("%s: err = %v, want ErrSkip", what, err)
		}
	}
	skip("man serving", f.item(t, "offer:7:"+itoa(able)), now)
	skip("after the deadline", f.item(t, "offer:7:"+itoa(norris)), deadline)
	if _, err := f.d.Exec(`UPDATE services SET frozen_at = '2027-01-01T22:00:00Z' WHERE id = ?`, f.ss[1].ID); err != nil {
		t.Fatal(err)
	}
	skip("frozen", f.item(t, "offer:7:"+itoa(norris)), now)
	if _, err := f.d.Exec(`UPDATE services SET frozen_at = NULL WHERE id = ?`, f.ss[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`UPDATE assignments SET state = 'confirmed', officer_id = ? WHERE id = ?`,
		f.officerID(t, "Deacon Oakley"), w10.ID); err != nil {
		t.Fatal(err)
	}
	skip("filled", f.item(t, "offer:7:"+itoa(norris)), now)
}

// CRC-1: a man who claims a position is sent it, confirmed, with a
// release link valid until the service starts.
func TestComposerClaimed(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	w10 := f.at(t, 1, "W10")
	norris := f.officerID(t, "Deacon Norris")
	if _, err := f.d.Exec(`UPDATE assignments SET state = 'confirmed', officer_id = ? WHERE id = ?`, norris, w10.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := notice.EnqueueClaimed(ctx, f.d, w10.ID, norris, 3, now); err != nil {
		t.Fatal(err)
	}
	it := f.item(t, "claimed:"+itoa(w10.ID)+":"+itoa(norris)+":3")
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "claimed.subject", m.Subject+"\n")
	golden(t, "claimed.txt", masked(m.Text))
	golden(t, "claimed.html", masked(m.HTML))
	noContacts(t, m)
	ls := linkRE(m.Text)
	starts, _ := f.ss[1].StartsAt()
	if len(ls) != 1 {
		t.Fatalf("links = %v", ls)
	}
	if tok := f.tokenFor(t, ls[0]); tok.Action != token.Release || tok.AssignmentID != w10.ID || !tok.ExpiresAt.Equal(starts) {
		t.Errorf("release token = %+v", tok)
	}
	if _, err := f.d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL WHERE id = ?`, w10.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after he released it: err = %v, want ErrSkip", err)
	}
}
