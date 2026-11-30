package notice_test

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

func (f fx) officerID(t *testing.T, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func (f fx) joinStandby(t *testing.T, svc int, name string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := standby.Join(ctx, tx, f.ss[svc].ID, f.officerID(t, name), at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// item returns the queued item with a send key.
func (f fx) item(t *testing.T, key string) outbox.Item {
	t.Helper()
	its, err := outbox.List(context.Background(), f.d)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range its {
		if it.SendKey == key {
			return it
		}
	}
	t.Fatalf("no item %q", key)
	return outbox.Item{}
}

func (f fx) tokenFor(t *testing.T, link string) token.Token {
	t.Helper()
	i := strings.LastIndex(link, "/a/")
	tok, err := token.Lookup(context.Background(), f.d, strings.TrimRight(link[i+3:], `"`), now)
	if err != nil {
		t.Fatalf("token in %q: %v", link, err)
	}
	return tok
}

// STB-1: when a date publishes, each officer who could stand by gets one
// invitation; men serving in every service and TEs get none.
func TestEnqueueStandbyInvites(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	n, err := notice.EnqueueStandbyInvites(ctx, f.d, "2027-01-03", now)
	if err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(ctx, f.d)
	got := map[person.Ref]bool{}
	for _, it := range its {
		if it.Kind != notice.KindStandbyInvite {
			t.Errorf("unexpected item %s", it.SendKey)
		}
		got[it.To] = true
	}
	if n == 0 || n != len(its) || len(got) != n {
		t.Fatalf("queued %d, %d items, %d people", n, len(its), len(got))
	}
	for _, name := range []string{"Deacon Norris", "Deacon Zeller"} { // Team B, off duty in January
		if !got[person.OfficerRef(f.officerID(t, name))] {
			t.Errorf("%s not invited", name)
		}
	}
	for _, name := range []string{"Elder Able", "Pastor Allen"} { // serves both; a TE
		if got[person.OfficerRef(f.officerID(t, name))] {
			t.Errorf("%s invited", name)
		}
	}
	if again, _ := notice.EnqueueStandbyInvites(ctx, f.d, "2027-01-03", now); again != 0 {
		t.Errorf("second call queued %d", again)
	}
}

// STB-1, STB-2, ACC-5: the invitation has one sign-up link per service
// he can still stand by for, each valid until that service starts.
func TestComposerStandbyInvite(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	if _, err := notice.EnqueueStandbyInvites(ctx, f.d, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	norris := person.OfficerRef(f.officerID(t, "Deacon Norris"))
	it := f.item(t, "standby-invite:2027-01-03:"+norris.String())
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "standby-invite.subject", m.Subject+"\n")
	golden(t, "standby-invite.txt", masked(m.Text))
	golden(t, "standby-invite.html", masked(m.HTML))
	noContacts(t, m)
	links := linkRE(m.Text)
	if len(links) != 2 {
		t.Fatalf("links = %v, want 2", links)
	}
	for i, l := range links {
		tok := f.tokenFor(t, l)
		starts, _ := f.ss[i].StartsAt()
		if tok.Action != token.StandbyJoin || tok.ServiceID != f.ss[i].ID || tok.OfficerID != norris.ID ||
			!tok.ExpiresAt.Equal(starts) {
			t.Errorf("link %d token = %+v", i, tok)
		}
	}

	// Once he's on the first service's list, only the second is offered;
	// once on both, the invitation is skipped.
	f.joinStandby(t, 0, "Deacon Norris", now)
	m, err = f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	if ls := linkRE(m.Text); len(ls) != 1 || f.tokenFor(t, ls[0]).ServiceID != f.ss[1].ID {
		t.Errorf("after joining the 1st: links = %v", ls)
	}
	f.joinStandby(t, 1, "Deacon Norris", now)
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("on both lists: err = %v, want ErrSkip", err)
	}
}

// STB-2: joining is confirmed with a withdraw link valid until the
// service starts. It isn't sent once he has left the list.
func TestComposerStandbyJoined(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	f.joinStandby(t, 0, "Deacon Norris", now)
	id := f.officerID(t, "Deacon Norris")
	if _, err := notice.EnqueueStandbyJoined(ctx, f.d, f.ss[0].ID, id, 1, now); err != nil {
		t.Fatal(err)
	}
	it := f.item(t, "standby-joined:"+itoa(f.ss[0].ID)+":"+itoa(id)+":1")
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "standby-joined.subject", m.Subject+"\n")
	golden(t, "standby-joined.txt", masked(m.Text))
	golden(t, "standby-joined.html", masked(m.HTML))
	noContacts(t, m)
	ls := linkRE(m.Text)
	starts, _ := f.ss[0].StartsAt()
	if len(ls) != 1 {
		t.Fatalf("links = %v", ls)
	}
	if tok := f.tokenFor(t, ls[0]); tok.Action != token.StandbyWithdraw || tok.ServiceID != f.ss[0].ID ||
		tok.OfficerID != id || !tok.ExpiresAt.Equal(starts) {
		t.Errorf("withdraw token = %+v", tok)
	}
	if err := standby.Withdraw(ctx, f.d, f.ss[0].ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after withdrawing: err = %v, want ErrSkip", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

var tokenRE = regexp.MustCompile(`/a/[A-Za-z0-9_-]{22}`)

// masked replaces link tokens, which are random, for golden files.
func masked(s string) string { return tokenRE.ReplaceAllString(s, "/a/TOKEN") }
