package notice_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// EVE-7: the dropped man is told plainly, with no links; an RE is told
// he keeps his rotation place.
func TestRenderEveningDroppedEmail(t *testing.T) {
	n := eveningSample(notice.KindEveningDropped)
	n.ConfirmURL, n.ReleaseURL, n.GuideURL = "", "", ""
	n.Position.Code, n.Position.Side, n.Position.Spot = "LC", "L", "center"
	n.InRotation = true
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "evening-dropped.subject", m.Subject+"\n")
	golden(t, "evening-dropped.txt", m.Text)
	golden(t, "evening-dropped.html", m.HTML)
	for _, want := range []string{"Lakeside center", "no longer need to serve", "keep your place"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(m.Text, "/a/") || strings.Contains(m.HTML, "/a/") {
		t.Error("carries an action link")
	}
	n.InRotation = false // a deacon
	if m, _ := notice.RenderEmail(n); strings.Contains(m.Text, "rotation") {
		t.Error("a deacon is told about the rotation")
	}
}

// EVE-7, EVE-8, EVE-12: the day-of lead's list of late changes.
func TestRenderEveningChangedEmail(t *testing.T) {
	n := eveningSample(notice.KindEveningChanged)
	n.To.Name = "Elder Archer"
	n.Changes = []string{"Lakeside center (LC): Pastor Dixon serves; Elder Ellis is no longer needed.",
		"Wayside side (WS): Deacon Cole is placed."}
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "evening-changed.subject", m.Subject+"\n")
	golden(t, "evening-changed.txt", m.Text)
	golden(t, "evening-changed.html", m.HTML)
	for _, c := range n.Changes {
		if !strings.Contains(m.Text, c) || !strings.Contains(m.HTML, c) {
			t.Errorf("missing %q", c)
		}
	}
}

// The dropped notice is skipped for a man never told of the service, one
// who serves in it again, and once the service has started.
func TestComposerEveningDropped(t *testing.T) {
	ctx := context.Background()
	f, s := eveningFx(t, true, "Pastor Allen")
	f.d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, s.ID)
	as, _ := lineup.Assignments(ctx, f.d, s.ID)
	var ls lineup.Assignment
	for _, a := range as {
		if a.Position.Code == "LS" {
			ls = a
		}
	}
	man := ls.OfficerID
	drop := func() outbox.Item {
		t.Helper()
		tx, _ := f.d.BeginTx(ctx, nil)
		if _, err := lineup.Release(ctx, tx, ls.ID, man, "admin-ui"); err != nil {
			t.Fatal(err)
		}
		if _, err := notice.EnqueueEveningDropped(ctx, tx, ls.ID, man, now); err != nil {
			t.Fatal(err)
		}
		tx.Commit()
		its, _ := outbox.List(ctx, f.d)
		return its[len(its)-1]
	}
	it := drop()
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("never told: %v, want skip", err)
	}
	// Told of his position: the notice goes.
	tx, _ := f.d.BeginTx(ctx, nil)
	a := ls
	a.OfficerID = man
	notice.EnqueueAssigned(ctx, tx, a, now)
	tx.Commit()
	f.d.Exec(`UPDATE outbox SET status = 'sent' WHERE kind = 'assigned'`)
	m, err := f.render(t, it, now)
	if err != nil || !strings.Contains(m.Text, "keep your place") || m.To.Address == "" {
		t.Fatalf("told: %v\n%s", err, m.Text)
	}
	noContacts(t, m)
	if _, err := f.render(t, it, time.Date(2027, 1, 17, 23, 0, 0, 0, time.UTC)); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after the start: %v, want skip", err)
	}
	// Back in the service: no longer applies.
	f.d.Exec(`UPDATE assignments SET state = 'assigned', officer_id = ? WHERE id = ?`, man, ls.ID)
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("serving again: %v, want skip", err)
	}
}

// The lead's notice goes to the service's lead only, and not with none.
func TestComposerEveningChanged(t *testing.T) {
	ctx := context.Background()
	f, s := eveningFx(t, true, "Pastor Allen")
	lead, err := dayof.Lead(ctx, f.d, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := notice.EnqueueEveningChanged(ctx, f.d, s.ID, nil, now); ok || err != nil {
		t.Errorf("no changes: %v, %v", ok, err)
	}
	if ok, err := notice.EnqueueEveningChanged(ctx, f.d, s.ID, []string{"Wayside side (WS): Deacon Cole is placed."}, now); !ok || err != nil {
		t.Fatalf("queued: %v, %v", ok, err)
	}
	its, _ := outbox.List(ctx, f.d)
	it := its[len(its)-1]
	if it.To != lead.Ref {
		t.Errorf("to %v, want the lead %v", it.To, lead.Ref)
	}
	m, err := f.render(t, it, now)
	if err != nil || !strings.Contains(m.Text, "Deacon Cole is placed") {
		t.Fatalf("%v\n%s", err, m.Text)
	}
	noContacts(t, m)
	archer, _ := person.Lookup(ctx, f.d, person.OfficerRef(f.officerID(t, "Elder Archer")))
	if err := dayof.SetForService(ctx, f.d, s.ID, archer.Ref.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("no longer the lead: %v, want skip", err)
	}
	if err := dayof.ClearDefault(ctx, f.d); err != nil {
		t.Fatal(err)
	}
	dayof.ClearForService(ctx, f.d, s.ID)
	if ok, err := notice.EnqueueEveningChanged(ctx, f.d, s.ID, []string{"x"}, now); ok || err != nil {
		t.Errorf("no lead: %v, %v", ok, err)
	}
}
