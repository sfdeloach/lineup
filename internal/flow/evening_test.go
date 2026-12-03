package flow_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// The January 2027 evening: Sunday Jan 17 at 6:00 pm. Generated from
// Jan 3, reminded Jan 5 9:00 am, published Jan 7 9:00 am, deadline Jan 15
// 5:00 pm.
const janEvening = "2027-01-evening"

func eveningService(t *testing.T, d *sql.DB) lineup.Service {
	t.Helper()
	ss, err := lineup.ForOccasion(context.Background(), d, janEvening)
	if err != nil || len(ss) != 1 {
		t.Fatalf("January evening: %v %v", ss, err)
	}
	return ss[0]
}

func officerID(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func rotationOrder(t *testing.T, d *sql.DB) []int64 {
	t.Helper()
	ms, err := rotation.Order(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return rotation.IDs(ms)
}

func enterEvening(t *testing.T, d *sql.DB, e evening.Entry, at time.Time) (flow.Entered, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	e.Occasion = janEvening
	r, err := flow.EnterEvening(ctx, tx, e, "admin-ui", at)
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}

func count(t *testing.T, d *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func byCode(t *testing.T, d *sql.DB, s lineup.Service) map[string]lineup.Assignment {
	t.Helper()
	as, err := lineup.Assignments(context.Background(), d, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]lineup.Assignment{}
	for _, a := range as {
		m[a.Position.Code] = a
	}
	return m
}

// GEN-5: with nothing entered, administrators are reminded 12 days
// before, and the lineup is held at 10 days with an alert. Entering the
// preacher and TEs then publishes it at once; the TEs are confirmed and
// not emailed, the REs are emailed (NOT-1), viewers get the lineup.
func TestEveningHeldThenEntered(t *testing.T) {
	d := dbtest.Seeded(t)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	s := eveningService(t, d)
	if s.Status != lineup.Draft {
		t.Fatalf("evening = %+v", s)
	}
	for code, a := range byCode(t, d, s) {
		if a.State != lineup.Open {
			t.Errorf("%s = %s before entry, want open", code, a.State)
		}
	}

	tickFull(t, d, eastern("2027-01-05 08:59"))
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'evening-missing'`); n != 0 {
		t.Fatalf("reminded early: %d", n)
	}
	tickFull(t, d, eastern("2027-01-05 09:00"))
	admins := count(t, d, `SELECT count(*) FROM role_grants WHERE role = 'admin'`)
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'evening-missing'`); n != admins || admins == 0 {
		t.Fatalf("reminders = %d, want one per administrator (%d)", n, admins)
	}
	if n := count(t, d, `SELECT count(*) FROM alerts WHERE key LIKE 'evening-missing:%'`); n != 1 {
		t.Errorf("reminder alerts = %d, want 1", n)
	}
	tickFull(t, d, eastern("2027-01-06 09:00")) // nothing more
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'evening-missing'`); n != admins {
		t.Errorf("reminded again: %d", n)
	}

	tickFull(t, d, eastern("2027-01-07 09:00"))
	if s = eveningService(t, d); s.Status != lineup.Draft {
		t.Fatalf("published without an entry: %+v", s)
	}
	if n := count(t, d, `SELECT count(*) FROM alerts WHERE key = ?`, "evening-held:"+itoa64(s.ID)); n != 1 {
		t.Errorf("held alerts = %d, want 1", n)
	}
	if n := count(t, d, `SELECT count(*) FROM jobs WHERE service_id = ? AND kind = 'publish' AND note LIKE 'held:%'`, s.ID); n != 1 {
		t.Errorf("publish job not marked held")
	}

	allen, brooks := officerID(t, d, "Pastor Allen"), officerID(t, d, "Pastor Brooks")
	order := rotationOrder(t, d)
	before := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'assigned'`)
	r, err := enterEvening(t, d, evening.Entry{Guest: true, TEs: []evening.TE{{ID: allen}, {ID: brooks}}},
		eastern("2027-01-08 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Published || r.Frozen || len(r.Fill.Picked) != 4 {
		t.Errorf("entered = %+v", r)
	}
	if s = eveningService(t, d); s.Status != lineup.Published || s.Frozen() {
		t.Fatalf("after entry: %+v", s)
	}
	m := byCode(t, d, s)
	if m["LT"].OfficerID != allen || m["LS"].OfficerID != brooks || m["LT"].State != lineup.Confirmed {
		t.Errorf("Lakeside TEs = %+v, %+v", m["LT"], m["LS"])
	}
	for i, code := range []string{"WT", "WS", "WC", "LC"} {
		if m[code].OfficerID != order[i] || m[code].State != lineup.Assigned {
			t.Errorf("%s = %d %s, want %d assigned", code, m[code].OfficerID, m[code].State, order[i])
		}
	}
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'assigned'`) - before; n != 4 {
		t.Errorf("assignment emails = %d, want 4 (REs only)", n)
	}
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'assigned' AND officer_id IN (?, ?)`, allen, brooks); n != 0 {
		t.Errorf("TEs emailed: %d", n)
	}
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE send_key LIKE 'lineup-published:2027-01-17:%'`); n == 0 {
		t.Error("viewers not sent the published lineup")
	}
	// EVE-1: once the service has started, the entry can't change.
	if _, err := enterEvening(t, d, evening.Entry{Guest: true}, eastern("2027-01-17 18:00")); !errors.Is(err, flow.ErrEveningStarted) {
		t.Errorf("entry after the start: %v, want ErrEveningStarted", err)
	}
}

func itoa64(n int64) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa64(n/10) + string(rune('0'+n%10))
}

// GEN-5, REC-1, NOT-11: a held lineup's deadline sends nothing; entered
// only after the deadline, it is published and frozen at once, and
// viewers get the published and the frozen lineup then.
func TestEveningEnteredAfterDeadline(t *testing.T) {
	d := dbtest.Seeded(t)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	tickFull(t, d, eastern("2027-01-07 09:00"))
	tickFull(t, d, eastern("2027-01-15 17:00"))
	day := `SELECT count(*) FROM outbox WHERE send_key LIKE ? || ':2027-01-17:%'`
	for _, k := range []string{"lineup-frozen", "deadline-summary", "lineup-published"} {
		if n := count(t, d, day, k); n != 0 {
			t.Errorf("held lineup's deadline queued %d %s", n, k)
		}
	}
	r, err := enterEvening(t, d, evening.Entry{Guest: true}, eastern("2027-01-16 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if s := eveningService(t, d); !r.Published || !r.Frozen || s.Status != lineup.Published || !s.Frozen() {
		t.Errorf("entered = %+v, service = %+v", r, s)
	}
	for _, k := range []string{"lineup-frozen", "lineup-published"} {
		if n := count(t, d, day, k); n == 0 {
			t.Errorf("no %s after entering", k)
		}
	}
}

// GEN-5: a service generated after its publish time (added at short
// notice) is held at once; the reminder, being past, isn't sent.
func TestEveningAddedLateHeldNotReminded(t *testing.T) {
	d := dbtest.Seeded(t)
	tickFull(t, d, eastern("2027-01-08 10:00")) // publish was Jan 7; generated now
	s := eveningService(t, d)
	if s.Status != lineup.Draft {
		t.Fatalf("evening = %+v", s)
	}
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'evening-missing'`); n != 0 {
		t.Errorf("reminder sent after the publish time: %d", n)
	}
	if n := count(t, d, `SELECT count(*) FROM alerts WHERE key LIKE 'evening-held:%'`); n != 1 {
		t.Errorf("held alerts = %d, want 1", n)
	}
}

// EVE-3, EVE-4, GEN-2: entered ahead, the draft is picked; an RE marked
// unavailable is replaced by the next and keeps his place; it publishes
// on time; at the start the REs serving move to the back, while the man
// who released and the unavailable man keep their places.
func TestEveningRotationThroughService(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	allen := officerID(t, d, "Pastor Allen")
	r, err := enterEvening(t, d, evening.Entry{PreacherID: officerID(t, d, "Pastor Brooks"),
		TEs: []evening.TE{{ID: allen}}}, eastern("2027-01-01 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Service.ID != 0 || r.Published {
		t.Errorf("entered before generation = %+v", r)
	}
	o := rotationOrder(t, d)
	tickFull(t, d, eastern("2027-01-04 08:00"))
	s := eveningService(t, d)
	if got := byCode(t, d, s)["WT"].OfficerID; got != o[0] {
		t.Fatalf("WT = %d, want the first in the order %d", got, o[0])
	}

	// The first man becomes unavailable: the draft is picked again.
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, err := unavail.Add(ctx, tx, unavail.Entry{OfficerID: o[0], From: "2027-01-17", To: "2027-01-17", Evening: true},
		"admin-ui", "2027-01-04", eastern("2027-01-04 10:00"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := flow.ApplyUnavailable(ctx, tx, e, "admin-ui", eastern("2027-01-04 10:00")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	m := byCode(t, d, s)
	picked := []int64{m["WT"].OfficerID, m["WS"].OfficerID, m["WC"].OfficerID, m["LC"].OfficerID, m["LS"].OfficerID}
	if !slices.Equal(picked, o[1:6]) || m["LT"].OfficerID != allen {
		t.Fatalf("after unavailability picked %v, want %v", picked, o[1:6])
	}

	tickFull(t, d, eastern("2027-01-07 09:00"))
	if s = eveningService(t, d); s.Status != lineup.Published {
		t.Fatalf("not published on time: %+v", s)
	}

	// o[1] releases his position.
	tx, _ = d.BeginTx(ctx, nil)
	if _, err := lineup.Release(ctx, tx, byCode(t, d, s)["WT"].ID, o[1], "test"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// EVE-4 [S7]: nothing moves during the service day, so the day-of
	// lead's check-in marks can count.
	tickFull(t, d, eastern("2027-01-17 23:59"))
	if got := rotationOrder(t, d); !slices.Equal(got, o) {
		t.Fatalf("order moved during the service day: %v", got)
	}
	tickFull(t, d, eastern("2027-01-18 00:01"))
	want := append(append([]int64{o[0], o[1]}, o[6:]...), o[2:6]...)
	got := rotationOrder(t, d)
	// Someone may have claimed the released spot from standby or the RE
	// tier; nobody was on standby and tier 2 waits 24 hours, so not here.
	if !slices.Equal(got, want) {
		t.Errorf("order after the service = %v, want %v", got, want)
	}
	tickFull(t, d, eastern("2027-01-18 01:00"))
	if again := rotationOrder(t, d); !slices.Equal(again, want) {
		t.Errorf("moved twice: %v", again)
	}
}
