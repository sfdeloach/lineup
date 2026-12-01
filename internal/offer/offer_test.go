package offer_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/standby"
)

// The 2027-01-03 services: the 1st starts Sunday 9:30 am Eastern, the
// deadline is Friday January 1 at 5:00 pm, and January is Team A's month.
var (
	start    = time.Date(2027, 1, 3, 9, 30, 0, 0, lineup.Zone)
	deadline = time.Date(2027, 1, 1, 17, 0, 0, 0, lineup.Zone)
	now      = time.Date(2026, 12, 26, 10, 0, 0, 0, lineup.Zone) // well over 72 hours out
)

// CRC-6: the next tier is due 24 hours on, or 4 hours into the last 72
// hours before the service, whichever is first.
func TestNextDue(t *testing.T) {
	for _, c := range []struct{ before, wantBefore time.Duration }{
		{100 * time.Hour, 76 * time.Hour}, // a full 24 hours
		{80 * time.Hour, 68 * time.Hour},  // 4 hours into the last 72
		{73 * time.Hour, 68 * time.Hour},
		{72 * time.Hour, 68 * time.Hour},
		{50 * time.Hour, 46 * time.Hour}, // inside the 72 hours: 4 hours
	} {
		got := offer.NextDue(start.Add(-c.before), start)
		if want := start.Add(-c.wantBefore); !got.Equal(want) {
			t.Errorf("tier began %v before: next due %v before, want %v before", c.before, start.Sub(got), c.wantBefore)
		}
	}
}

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
	s, _ := lineup.GetService(context.Background(), d, ss[0].ID)
	return fx{d, s}
}

func (f fx) officer(t *testing.T, name string) officer.Officer {
	t.Helper()
	o, err := officer.ByName(context.Background(), f.d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (f fx) tx(t *testing.T, fn func(tx *sql.Tx) error) {
	t.Helper()
	tx, err := f.d.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f fx) join(t *testing.T, name string, at time.Time) {
	t.Helper()
	id := f.officer(t, name).ID
	f.tx(t, func(tx *sql.Tx) error { return standby.Join(context.Background(), tx, f.svc.ID, id, at) })
}

// release opens a deacon's position in the 1st service and returns it.
func (f fx) release(t *testing.T) lineup.Assignment {
	t.Helper()
	as, _ := lineup.Assignments(context.Background(), f.d, f.svc.ID)
	for _, a := range as {
		o, _ := officer.Get(context.Background(), f.d, a.OfficerID)
		if o.Office == officer.Deacon {
			f.tx(t, func(tx *sql.Tx) error {
				_, err := lineup.Release(context.Background(), tx, a.ID, a.OfficerID, "test")
				return err
			})
			got, _ := lineup.GetAssignment(context.Background(), f.d, a.ID)
			return got
		}
	}
	t.Fatal("no deacon in the 1st service")
	return lineup.Assignment{}
}

func (f fx) open(t *testing.T, a lineup.Assignment, at time.Time, atPublish bool) offer.Opening {
	t.Helper()
	var o offer.Opening
	f.tx(t, func(tx *sql.Tx) error {
		var err error
		o, err = offer.Open(context.Background(), tx, a.ID, 0, at, atPublish)
		return err
	})
	return o
}

func (f fx) opening(t *testing.T, id int64) offer.Opening {
	t.Helper()
	os, err := offer.ForService(context.Background(), f.d, f.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range os {
		if o.ID == id {
			return o
		}
	}
	t.Fatalf("no opening %d", id)
	return offer.Opening{}
}

// offered returns the officers sent an offer, in order, by tier.
func (f fx) offered(t *testing.T, openingID int64) map[int][]officer.Officer {
	t.Helper()
	rows, err := f.d.Query(`SELECT officer_id, tier FROM offers WHERE opening_id = ? ORDER BY id`, openingID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	m := map[int][]officer.Officer{}
	for rows.Next() {
		var id int64
		var tier int
		rows.Scan(&id, &tier)
		o, _ := officer.Get(context.Background(), f.d, id)
		m[tier] = append(m[tier], o)
	}
	return m
}

func (f fx) sweep(t *testing.T, at time.Time) offer.Stats {
	t.Helper()
	st, err := offer.Sweep(context.Background(), f.d, at)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f fx) serving(t *testing.T, id int64) bool {
	t.Helper()
	s, err := standby.Serving(context.Background(), f.d, f.svc.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// CRC-3, CRC-5, NOT-4: a morning release goes to standby at once, then
// after 24 hours to the on-duty team's deacons, then after another 24 to
// the off-duty deacons. REs are never notified; nobody is offered it
// twice, and nobody already serving is offered it.
func TestMorningTiers(t *testing.T) {
	f := fixture(t)
	f.join(t, "Deacon Norris", now.Add(-time.Hour))
	f.join(t, "Deacon Oakley", now.Add(-time.Hour))
	a := f.release(t)
	o := f.open(t, a, now, false)
	if o.Tier != offer.Standby || !o.NextAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("opened %+v", o)
	}
	got := f.offered(t, o.ID)
	if len(got[1]) != 2 || got[1][0].Name != "Deacon Norris" || got[1][1].Name != "Deacon Oakley" {
		t.Errorf("standby tier went to %v", got[1])
	}

	if st := f.sweep(t, now.Add(24*time.Hour-time.Minute)); st.Moved != 0 {
		t.Error("tier 2 went out early")
	}
	f.sweep(t, now.Add(24*time.Hour))
	got = f.offered(t, o.ID)
	if len(got[2]) == 0 {
		t.Fatal("no on-duty deacons offered")
	}
	for _, x := range got[2] {
		if x.Office != officer.Deacon || x.Team != "A" || f.serving(t, x.ID) {
			t.Errorf("tier 2 offered to %s (%s %s)", x.Name, x.Office, x.Team)
		}
	}
	if o = f.opening(t, o.ID); o.Tier != offer.Second || !o.NextAt.Equal(now.Add(48*time.Hour)) {
		t.Errorf("after tier 2: %+v", o)
	}

	f.sweep(t, now.Add(48*time.Hour))
	got = f.offered(t, o.ID)
	if len(got[3]) == 0 {
		t.Fatal("no off-duty deacons offered")
	}
	for _, x := range got[3] {
		if x.Office != officer.Deacon || x.Team != "B" || x.Name == "Deacon Norris" || x.Name == "Deacon Oakley" {
			t.Errorf("tier 3 offered to %s (%s %s)", x.Name, x.Office, x.Team)
		}
	}

	// No tier left: it stays open, with nothing more due.
	f.sweep(t, now.Add(72*time.Hour))
	if o = f.opening(t, o.ID); o.Status != offer.StatusOpen || !o.NextAt.IsZero() {
		t.Errorf("after the last tier: %+v", o)
	}
	// One outbox offer per man offered, no duplicates.
	its, _ := outbox.List(context.Background(), f.d)
	n := 0
	for _, it := range its {
		if it.Kind == notice.KindOffer {
			n++
		}
	}
	if total := len(got[1]) + len(got[2]) + len(got[3]); n != total {
		t.Errorf("%d offers queued, want %d", n, total)
	}
}

// CRC-6: a tier is skipped at once when nobody is in it, except at
// publishing (CRC-10), when the standby tier waits for volunteers.
func TestEmptyStandbyTier(t *testing.T) {
	f := fixture(t)
	a := f.release(t)
	o := f.open(t, a, now, false)
	if o.Tier != offer.Second || len(f.offered(t, o.ID)[2]) == 0 {
		t.Errorf("release with no standby: %+v", o)
	}

	g := fixture(t)
	b := g.release(t)
	p := g.open(t, b, now, true)
	if p.Tier != offer.Standby || !p.NextAt.Equal(now.Add(24*time.Hour)) || len(g.offered(t, p.ID)) != 0 {
		t.Errorf("at publishing: %+v", p)
	}
}

// CRC-4: evening offers go to standby, then every active RE not already
// serving; deacons only by administrator override.
func TestEveningRecipients(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	res, err := f.d.Exec(`INSERT INTO services (date, format, service_no, deacon_team, status, start_time)
		VALUES ('2027-01-17', 'evening', 1, 'A', 'published', '18:00')`)
	if err != nil {
		t.Fatal(err)
	}
	eve, _ := res.LastInsertId()
	s, _ := lineup.GetService(ctx, f.d, eve)
	able := f.officer(t, "Elder Able")
	// There are no evening positions yet; any position will do.
	if _, err := f.d.Exec(`INSERT INTO assignments (service_id, position_id, officer_id, state, updated_by)
		SELECT ?, id, ?, 'assigned', 'test' FROM positions ORDER BY id LIMIT 1`, eve, able.ID); err != nil {
		t.Fatal(err)
	}
	if offer.Last("evening") != offer.Second || offer.Last("morning") != offer.Third {
		t.Error("wrong last tiers")
	}
	rs, err := offer.Recipients(ctx, f.d, offer.Opening{ServiceID: eve}, s, offer.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) == 0 {
		t.Fatal("no REs offered")
	}
	for _, x := range rs {
		if x.Office != officer.RE || x.ID == able.ID {
			t.Errorf("evening offer to %s (%s)", x.Name, x.Office)
		}
	}
	if rs, _ := offer.Recipients(ctx, f.d, offer.Opening{ServiceID: eve}, s, offer.Third); len(rs) != 0 {
		t.Errorf("evening has a third tier: %v", rs)
	}
}

// NFR-7: after downtime a due tier goes out late and alerts.
func TestSweepCatchesUpAndAlerts(t *testing.T) {
	f := fixture(t)
	a := f.release(t)
	o := f.open(t, a, now, true)
	f.sweep(t, now.Add(30*time.Hour))
	if o = f.opening(t, o.ID); o.Tier != offer.Second {
		t.Errorf("after catching up: %+v", o)
	}
	as, _ := alert.Open(context.Background(), f.d)
	if len(as) != 1 || as[0].Kind != alert.OfferLate {
		t.Errorf("alerts %+v, want one offer-late", as)
	}
	if st := f.sweep(t, now.Add(30*time.Hour)); st.Moved != 0 {
		t.Error("swept twice")
	}
}

// REC-1: offers stop at the deadline: no new opening, and a due tier
// closes the opening instead. A cancelled service closes too.
func TestNothingAfterDeadlineOrCancel(t *testing.T) {
	f := fixture(t)
	a := f.release(t)
	f.tx(t, func(tx *sql.Tx) error {
		if _, err := offer.Open(context.Background(), tx, a.ID, 0, deadline, false); !errors.Is(err, offer.ErrClosed) {
			t.Errorf("open at the deadline: err = %v, want ErrClosed", err)
		}
		return nil
	})
	o := f.open(t, a, deadline.Add(-time.Hour), true)
	before := len(f.offered(t, o.ID))
	if st := f.sweep(t, deadline.Add(5*time.Hour)); st.Closed != 1 { // the next tier was due 4 hours on
		t.Errorf("sweep after the deadline: %+v", st)
	}
	if o = f.opening(t, o.ID); o.Status != offer.StatusClosed || len(f.offered(t, o.ID)) != before {
		t.Errorf("after the deadline: %+v", o)
	}

	g := fixture(t)
	b := g.release(t)
	p := g.open(t, b, now, true)
	if _, err := g.d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, g.svc.ID); err != nil {
		t.Fatal(err)
	}
	g.sweep(t, now.Add(24*time.Hour))
	if p = g.opening(t, p.ID); p.Status != offer.StatusClosed || len(g.offered(t, p.ID)) != 0 {
		t.Errorf("cancelled service: %+v", p)
	}
}

// STB-5: a man who joins standby while a position is being offered is
// offered it at once, once.
func TestNewStandbyIsOffered(t *testing.T) {
	f := fixture(t)
	a := f.release(t)
	o := f.open(t, a, now, false) // straight to tier 2: nobody on standby
	f.join(t, "Deacon Norris", now.Add(time.Hour))
	id := f.officer(t, "Deacon Norris").ID
	var n int
	f.tx(t, func(tx *sql.Tx) error {
		var err error
		n, err = offer.OfferNewStandby(context.Background(), tx, f.svc.ID, id, now.Add(time.Hour))
		return err
	})
	if n != 1 || len(f.offered(t, o.ID)[1]) != 1 {
		t.Errorf("new standby offered %d", n)
	}
	f.tx(t, func(tx *sql.Tx) error {
		var err error
		n, err = offer.OfferNewStandby(context.Background(), tx, f.svc.ID, id, now.Add(time.Hour))
		return err
	})
	if n != 0 {
		t.Errorf("offered again: %d", n)
	}
}

// The man who released a position is never offered it back, though he
// is no longer serving and is in the tier (found in the Mailpit check).
func TestReleaserNotOfferedBack(t *testing.T) {
	ctx := context.Background()
	f := fixture(t)
	as, _ := lineup.Assignments(ctx, f.d, f.svc.ID)
	var a lineup.Assignment
	for _, x := range as {
		if o, _ := officer.Get(ctx, f.d, x.OfficerID); o.Office == officer.Deacon && o.Team == "A" {
			a = x // on duty in January: in tier 2
			break
		}
	}
	by := a.OfficerID
	var o offer.Opening
	f.tx(t, func(tx *sql.Tx) error {
		if _, err := lineup.Release(ctx, tx, a.ID, by, "test"); err != nil {
			return err
		}
		var err error
		o, err = offer.Open(ctx, tx, a.ID, by, now, false)
		return err
	})
	got := f.offered(t, o.ID)
	if len(got[2]) == 0 {
		t.Fatal("no tier 2 offers")
	}
	for _, x := range got[2] {
		if x.ID == by {
			t.Errorf("%s was offered the position he released", x.Name)
		}
	}
	if o.ReleasedBy != by {
		t.Errorf("ReleasedBy = %d, want %d", o.ReleasedBy, by)
	}
}

// NOT-4: a man who let a position go is never offered it again, even by
// a later opening of the same position after someone else claimed and
// released it (stage6-08 carry-over).
func TestLeaverNotOfferedByLaterOpening(t *testing.T) {
	ctx := context.Background()
	f := fixture(t)
	as, _ := lineup.Assignments(ctx, f.d, f.svc.ID)
	var a lineup.Assignment
	for _, x := range as {
		if o, _ := officer.Get(ctx, f.d, x.OfficerID); o.Office == officer.Deacon && o.Team == "A" {
			a = x
			break
		}
	}
	first := a.OfficerID
	claimer := f.officer(t, "Deacon Norris").ID // off duty: not on the roster
	f.tx(t, func(tx *sql.Tx) error {
		if _, err := lineup.Release(ctx, tx, a.ID, first, "test"); err != nil {
			return err
		}
		if _, err := offer.Open(ctx, tx, a.ID, first, now, false); err != nil {
			return err
		}
		if _, err := lineup.Claim(ctx, tx, a.ID, claimer, "test"); err != nil {
			return err
		}
		if err := offer.Fill(ctx, tx, a.ID, now); err != nil {
			return err
		}
		_, err := lineup.Release(ctx, tx, a.ID, claimer, "test")
		return err
	})
	var o offer.Opening
	f.tx(t, func(tx *sql.Tx) (err error) {
		o, err = offer.Open(ctx, tx, a.ID, claimer, now.Add(time.Hour), false)
		return err
	})
	got := f.offered(t, o.ID)
	if len(got[2]) == 0 {
		t.Fatal("no tier 2 offers")
	}
	for _, x := range got[2] {
		if x.ID == first || x.ID == claimer {
			t.Errorf("%s was offered a position he let go", x.Name)
		}
	}
}
