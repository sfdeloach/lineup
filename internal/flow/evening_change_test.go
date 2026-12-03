package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// pastorsEntry is a guest-preacher entry with the pastors named.
func pastorsEntry(t *testing.T, d *sql.DB, names ...string) evening.Entry {
	t.Helper()
	e := evening.Entry{Guest: true}
	for _, n := range names {
		e.TEs = append(e.TEs, evening.TE{ID: officerID(t, d, n)})
	}
	return e
}

// publishedEvening is the January evening entered with a guest preacher
// and the pastors named, published on time (Jan 7, 9:00 am), with every
// message so far marked sent.
func publishedEvening(t *testing.T, names ...string) (*sql.DB, lineup.Service) {
	t.Helper()
	d := dbtest.Seeded(t)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	if _, err := enterEvening(t, d, pastorsEntry(t, d, names...), eastern("2027-01-04 09:00")); err != nil {
		t.Fatal(err)
	}
	tickFull(t, d, eastern("2027-01-07 09:00"))
	s := eveningService(t, d)
	if s.Status != lineup.Published {
		t.Fatalf("not published: %+v", s)
	}
	sent(t, d)
	return d, s
}

// sent marks every queued message sent.
func sent(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`UPDATE outbox SET status = 'sent' WHERE status = 'queued'`); err != nil {
		t.Fatal(err)
	}
}

// queued lists the kinds and recipients (officer IDs) queued since sent.
func queued(t *testing.T, d *sql.DB) map[string][]int64 {
	t.Helper()
	rows, err := d.Query(`SELECT kind, coalesce(officer_id, 0) FROM outbox WHERE status = 'queued' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	m := map[string][]int64{}
	for rows.Next() {
		var k string
		var id int64
		rows.Scan(&k, &id)
		m[k] = append(m[k], id)
	}
	return m
}

// EVE-1, EVE-7, EVE-8, EVE-4: a published evening's TEs change both
// ways. A pastor added drops the RE picked last, who is told, loses his
// links, and keeps his place; a pastor removed adds the next RE, who is
// emailed his position. After the deadline the day-of lead is told. At
// the start only the men then serving move to the back.
func TestChangePublishedEvening(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	order := rotationOrder(t, d)
	m := byCode(t, d, s)
	last := m["LS"].OfficerID // the 5th RE picked
	if last != order[4] {
		t.Fatalf("LS = %s, want the 5th in the order", m["LS"].Name)
	}
	link, err := token.New(ctx, d, m["LS"].ID, last, token.Release, eastern("2027-01-17 18:00"))
	if err != nil {
		t.Fatal(err)
	}

	r, err := enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen", "Pastor Brooks"), eastern("2027-01-09 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Changed == nil || r.Changed.Late || len(r.Changed.Change.Of(lineup.SpotDrop)) != 1 {
		t.Fatalf("changed = %+v", r.Changed)
	}
	m = byCode(t, d, s)
	if m["LS"].Name != "Pastor Brooks" || m["LS"].State != lineup.Confirmed {
		t.Errorf("LS = %+v", m["LS"])
	}
	q := queued(t, d)
	if !slices.Equal(q["evening-dropped"], []int64{last}) || len(q) != 1 {
		t.Errorf("queued = %v, want only the dropped man's notice", q)
	}
	if _, err := token.Lookup(ctx, d, link, eastern("2027-01-09 10:01")); !errors.Is(err, token.ErrRevoked) {
		t.Errorf("dropped man's link: %v, want revoked", err)
	}
	if !slices.Equal(rotationOrder(t, d), order) {
		t.Error("the order moved before the start")
	}
	sent(t, d)

	// One pastor again: the next RE who can be picked is the man just
	// dropped, who kept his place. He is emailed his position again.
	r, err = enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen"), eastern("2027-01-10 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if adds := r.Changed.Change.Of(lineup.SpotAdd); len(adds) != 1 || adds[0].To.ID != last || adds[0].Code != "LS" {
		t.Errorf("adds = %+v", adds)
	}
	if q := queued(t, d); !slices.Equal(q["assigned"], []int64{last}) || len(q) != 1 {
		t.Errorf("queued = %v, want his assignment email", q)
	}
	sent(t, d)

	// After the deadline: three pastors. Two REs are dropped and told;
	// the day-of lead gets one message; nothing is offered.
	tickFull(t, d, eastern("2027-01-15 17:00"))
	sent(t, d)
	r, err = enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen", "Pastor Brooks", "Pastor Carter"), eastern("2027-01-16 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Changed.Late || r.Changed.Lead == "" || len(r.Changed.Change.Of(lineup.SpotDrop)) != 2 {
		t.Fatalf("late change = %+v", r.Changed)
	}
	q = queued(t, d)
	if len(q["evening-dropped"]) != 2 || len(q["evening-changed"]) != 1 || len(q["offer"]) != 0 {
		t.Errorf("queued = %v", q)
	}
	lead := officerID(t, d, r.Changed.Lead)
	if q["evening-changed"][0] != lead {
		t.Errorf("changed notice to %d, want the lead %d", q["evening-changed"][0], lead)
	}

	// After the service day, the three Wayside men move to the back; the
	// two dropped are now at the front.
	tickFull(t, d, eastern("2027-01-18 00:01"))
	want := append(append([]int64{}, order[3:]...), order[:3]...)
	if got := rotationOrder(t, d); !slices.Equal(got, want) {
		t.Errorf("order after the start = %v, want %v", got, want)
	}
}

// EVE-8: a spot a pastor leaves with nobody to pick opens and is
// offered in tiers before the deadline (CRC-4).
func TestChangePublishedEveningOpens(t *testing.T) {
	d, s := publishedEvening(t, "Pastor Allen", "Pastor Brooks")
	for _, x := range rotationOrder(t, d) {
		held := false
		for _, a := range byCode(t, d, s) {
			held = held || a.OfficerID == x
		}
		if !held {
			if _, err := unavail.Add(context.Background(), d, unavail.Entry{OfficerID: x, From: "2027-01-17", To: "2027-01-17", Evening: true},
				"test", "2027-01-01", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, err := enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen"), eastern("2027-01-09 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if opens := r.Changed.Change.Of(lineup.SpotOpen); len(opens) != 1 || opens[0].Code != "LS" {
		t.Fatalf("changes = %+v", r.Changed.Change.Spots)
	}
	os, err := offer.ForService(context.Background(), d, s.ID)
	if err != nil || len(os) != 1 || os[0].Status != offer.StatusOpen {
		t.Errorf("openings = %+v, %v", os, err)
	}
}

// EVE-1: a pastor taking an open spot stops its offers, and its claim
// links find it filled.
func TestChangePublishedEveningTakesOpen(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	ls := byCode(t, d, s)["LS"]
	release(t, d, ls, eastern("2027-01-08 10:00"))
	os, _ := offer.ForService(ctx, d, s.ID)
	if len(os) != 1 {
		t.Fatalf("openings = %+v", os)
	}
	if _, err := enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen", "Pastor Brooks"), eastern("2027-01-09 10:00")); err != nil {
		t.Fatal(err)
	}
	os, _ = offer.ForService(ctx, d, s.ID)
	if os[0].Status != "closed" {
		t.Errorf("opening = %+v, want closed", os[0])
	}
}

// release lets a man go of his position as his release link would:
// it opens and is offered (CRC-4).
func release(t *testing.T, d *sql.DB, a lineup.Assignment, at time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := lineup.Release(ctx, tx, a.ID, a.OfficerID, lineup.OfficerActor(a.OfficerID)); err != nil {
		t.Fatal(err)
	}
	if _, err := offer.Open(ctx, tx, a.ID, a.OfficerID, at, false); err != nil && !errors.Is(err, offer.ErrClosed) {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func placeDeacon(t *testing.T, d *sql.DB, assignmentID, officerID int64, at time.Time) (string, error) {
	t.Helper()
	ctx := context.Background()
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	_, line, err := flow.PlaceEveningDeacon(ctx, tx, assignmentID, officerID, "admin-ui", at)
	if err != nil {
		return line, err
	}
	return line, tx.Commit()
}

// EVE-12, CRC-4, ACC-2: the administrator places a deacon in an open
// evening position. Its offers stop; he gets his position email (NOT-1);
// the rotation is unchanged. Released, it goes to standby, then REs,
// never to deacons. After the deadline the lead is told too.
func TestPlaceEveningDeacon(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	order := rotationOrder(t, d)
	wt := byCode(t, d, s)["WT"]
	release(t, d, wt, eastern("2027-01-08 10:00"))
	sent(t, d)
	cole := officerID(t, d, "Deacon Cole")
	line, err := placeDeacon(t, d, wt.ID, cole, eastern("2027-01-08 11:00"))
	if err != nil || !strings.Contains(line, "Deacon Cole is placed") {
		t.Fatalf("place: %q, %v", line, err)
	}
	if a := byCode(t, d, s)["WT"]; a.OfficerID != cole || a.State != lineup.Assigned {
		t.Errorf("WT = %+v", a)
	}
	if q := queued(t, d); !slices.Equal(q["assigned"], []int64{cole}) || len(q) != 1 {
		t.Errorf("queued = %v", q)
	}
	os, _ := offer.ForService(ctx, d, s.ID)
	if len(os) != 1 || os[0].Status != "closed" {
		t.Errorf("opening = %+v", os)
	}
	sent(t, d)

	// He releases: nobody on standby, so it goes to the REs not serving,
	// never back to him or other deacons.
	release(t, d, byCode(t, d, s)["WT"], eastern("2027-01-09 10:00"))
	q := queued(t, d)
	if len(q["offer"]) == 0 {
		t.Fatal("not offered")
	}
	for _, x := range q["offer"] {
		o, _ := officer.Get(ctx, d, x)
		if o.Office != officer.RE {
			t.Errorf("offered to %s (%s)", o.Name, o.Office)
		}
	}
	// An RE claims it; the deacon is placed in another spot after the
	// deadline, and the lead is told.
	tx, _ := d.BeginTx(ctx, nil)
	if _, err := flow.Claim(ctx, tx, byCode(t, d, s)["WT"].ID, q["offer"][0], 0, eastern("2027-01-09 11:00")); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	tickFull(t, d, eastern("2027-01-15 17:00"))
	ls := byCode(t, d, s)["LS"]
	tx, _ = d.BeginTx(ctx, nil)
	lineup.Release(ctx, tx, ls.ID, ls.OfficerID, "test")
	tx.Commit()
	sent(t, d)
	if _, err := placeDeacon(t, d, ls.ID, cole, eastern("2027-01-16 09:00")); err != nil {
		t.Fatal(err)
	}
	if q := queued(t, d); len(q["assigned"]) != 1 || len(q["evening-changed"]) != 1 {
		t.Errorf("late placement queued %v", q)
	}
	if _, err := placeDeacon(t, d, ls.ID, cole, eastern("2027-01-17 18:00")); !errors.Is(err, flow.ErrEveningStarted) {
		t.Errorf("after the start: %v", err)
	}
	// Deacons aren't in the rotation: the order moves only by the REs
	// who served.
	tickFull(t, d, eastern("2027-01-17 18:00"))
	for _, x := range rotationOrder(t, d) {
		if x == cole {
			t.Error("deacon in the rotation")
		}
	}
	if got := rotationOrder(t, d); len(got) != len(order) {
		t.Errorf("order length %d, want %d", len(got), len(order))
	}
}

// ACC-2: deacons are never invited to stand by for an evening service,
// can't join its standby list, and can't claim an evening position.
func TestDeaconsOutOfEvening(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen")
	n := count(t, d, `SELECT count(*) FROM outbox o JOIN officers x ON x.id = o.officer_id
		WHERE o.kind = 'standby-invite' AND x.office <> 'RE'`)
	if n != 0 || count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'standby-invite'`) == 0 {
		t.Errorf("non-RE invitations = %d", n)
	}
	cole, err := officer.Get(ctx, d, officerID(t, d, "Deacon Cole"))
	if err != nil {
		t.Fatal(err)
	}
	if err := standby.CanJoin(ctx, d, s, cole, eastern("2027-01-08 10:00")); !errors.Is(err, standby.ErrIneligible) {
		t.Errorf("deacon joins evening standby: %v", err)
	}
	wt := byCode(t, d, s)["WT"]
	release(t, d, wt, eastern("2027-01-08 10:00"))
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := flow.Claim(ctx, tx, wt.ID, cole.ID, 0, eastern("2027-01-08 11:00")); !errors.Is(err, flow.ErrCannotClaim) {
		t.Errorf("deacon claims: %v", err)
	}
}

// EVE-8, OFF-3: a pastor deactivated after his evening is published
// leaves the entry; the pastors left move up and the next RE in the
// rotation is added and emailed. The preview says so.
func TestDeactivatePastorEvening(t *testing.T) {
	ctx := context.Background()
	d, s := publishedEvening(t, "Pastor Allen", "Pastor Brooks")
	order := rotationOrder(t, d)
	allen := officerID(t, d, "Pastor Allen")
	at := eastern("2027-01-09 10:00")
	dz, err := flow.PreviewDeactivation(ctx, d, allen, at)
	if err != nil || len(dz.Released) != 1 || dz.Released[0].How != flow.HowNextRE {
		t.Fatalf("preview = %+v, %v", dz.Released, err)
	}
	tx, _ := d.BeginTx(ctx, nil)
	if _, err := flow.DeactivateOfficer(ctx, tx, allen, "admin-ui", at); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	m := byCode(t, d, s)
	if m["LT"].Name != "Pastor Brooks" || m["LS"].OfficerID != order[4] || m["LS"].State != lineup.Assigned {
		t.Errorf("LT %s, LS %s %s", m["LT"].Name, m["LS"].Name, m["LS"].State)
	}
	if q := queued(t, d); !slices.Equal(q["assigned"], []int64{order[4]}) || len(q["offer"]) != 0 {
		t.Errorf("queued = %v", q)
	}
}

// DAY-1, OFF-7: a day-of lead unavailable for a service is alerted at
// publishing (the summary's flag is tested in notice); he stays the
// lead.
func TestLeadUnavailableAlerted(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	if _, err := enterEvening(t, d, pastorsEntry(t, d, "Pastor Allen"), eastern("2027-01-04 09:00")); err != nil {
		t.Fatal(err)
	}
	s := eveningService(t, d)
	lead, err := dayof.Lead(ctx, d, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unavail.Add(ctx, d, unavail.Entry{OfficerID: lead.Ref.ID, From: "2027-01-17", To: "2027-01-17", Evening: true},
		"test", "2027-01-04", eastern("2027-01-04 10:00")); err != nil {
		t.Fatal(err)
	}
	tickFull(t, d, eastern("2027-01-07 09:00"))
	if n := count(t, d, `SELECT count(*) FROM alerts WHERE kind = 'day-of-lead' AND message LIKE ?`, "%"+lead.Name+"%"); n != 1 {
		t.Errorf("lead alerts = %d, want 1", n)
	}
	if l, _ := dayof.Lead(ctx, d, s.ID); l.Ref != lead.Ref {
		t.Error("the lead was changed")
	}
}
