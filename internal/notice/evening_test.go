package notice_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/roster"
)

func eveningSample(kind string) notice.Notice {
	n := sample(kind)
	n.Service = lineup.Service{Date: "2027-01-17", StartTime: "18:00", Format: "evening", ServiceNo: 1}
	n.StartsAt = time.Date(2027, 1, 17, 18, 0, 0, 0, lineup.Zone)
	n.Position = roster.Position{Code: "WT", Side: "W", Spot: "transept", Format: "evening"}
	n.GuideURL = "http://localhost:8080/guide/WT"
	return n
}

// NOT-1, EVE-2: an evening email names the position by its spot, the
// evening service, and has no trays line.
func TestRenderEveningAssignedEmail(t *testing.T) {
	m, err := notice.RenderEmail(eveningSample(notice.KindAssigned))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "evening-assigned.subject", m.Subject+"\n")
	golden(t, "evening-assigned.txt", m.Text)
	golden(t, "evening-assigned.html", m.HTML)
	if m.Subject != "Communion Sun Jan 17, evening service: Wayside transept" {
		t.Errorf("subject = %q", m.Subject)
	}
	for _, body := range []string{m.Text, m.HTML} {
		if strings.Contains(body, "Trays") || !strings.Contains(body, "Wayside transept") ||
			!strings.Contains(body, "Sunday, January 17, 2027, 6:00 pm") {
			t.Errorf("evening email:\n%s", body)
		}
	}
}

// GEN-5: the reminder to enter the preacher and TEs.
func TestRenderEveningMissingEmail(t *testing.T) {
	n := eveningSample(notice.KindEveningMissing)
	n.HoldAt = time.Date(2027, 1, 7, 9, 0, 0, 0, lineup.Zone)
	n.EnterURL = "http://localhost:8080/admin/evening/2027-01-evening"
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "evening-missing.subject", m.Subject+"\n")
	golden(t, "evening-missing.txt", m.Text)
	golden(t, "evening-missing.html", m.HTML)
	for _, want := range []string{"Thursday, January 7, 9:00 am", "/admin/evening/2027-01-evening"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// eveningFx is a seeded database with the January 2027 evening service
// generated as a draft: entered with a guest preacher and the TEs named,
// or not entered at all.
func eveningFx(t *testing.T, entered bool, tes ...string) (fx, lineup.Service) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Seeded(t)
	if entered {
		e := evening.Entry{Occasion: "2027-01-evening", Guest: true}
		for _, name := range tes {
			o, err := officer.ByName(ctx, d, name)
			if err != nil {
				t.Fatal(err)
			}
			e.TEs = append(e.TEs, evening.TE{ID: o.ID})
		}
		if _, err := evening.Save(ctx, d, e, "admin-ui", now); err != nil {
			t.Fatal(err)
		}
	}
	tx, _ := d.BeginTx(ctx, nil)
	defer tx.Rollback()
	s, _, err := lineup.GenerateEveningTx(ctx, tx, time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC), "18:00", "2027-01-evening")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return fx{d: d, ss: []lineup.Service{s}}, s
}

// NOT-11, EVE-11: viewers' evening lineup names the preacher, says the
// deacon assistants are arranged by the on-duty team, and names the
// positions by spot. Names only (ACC-7).
func TestComposerEveningViewerLineup(t *testing.T) {
	ctx := context.Background()
	f, s := eveningFx(t, true, "Pastor Allen")
	if _, err := f.d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := notice.EnqueueDay(ctx, f.d, notice.KindPublished, s.Date, now); err != nil {
		t.Fatal(err)
	}
	viewers, _ := access.Holders(ctx, f.d, access.Viewer)
	its, _ := outbox.List(ctx, f.d)
	var it outbox.Item
	for _, x := range its {
		if x.Kind == notice.KindPublished && x.To == viewers[0].Ref {
			it = x
		}
	}
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "evening-published.txt", m.Text)
	for _, want := range []string{"Evening service, 6:00 pm", "Preacher: a guest preacher",
		"Deacon assistants: Arranged by the on-duty deacon team.", "Lakeside transept", "Pastor Allen"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("viewer lineup missing %q:\n%s", want, m.Text)
		}
	}
	noContacts(t, m)
}

// GEN-5: the reminder no longer applies once the entry is saved.
func TestComposerEveningMissingSkips(t *testing.T) {
	ctx := context.Background()
	f, s := eveningFx(t, false)
	if n, err := notice.EnqueueEveningMissing(ctx, f.d, s.ID, now); err != nil || n == 0 {
		t.Fatalf("queued %d, %v", n, err)
	}
	its, _ := outbox.List(ctx, f.d)
	it := its[len(its)-1]
	m, err := f.render(t, it, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Text, "/admin/evening/2027-01-evening") {
		t.Errorf("text:\n%s", m.Text)
	}
	if _, err := evening.Save(ctx, f.d, evening.Entry{Occasion: "2027-01-evening", Guest: true}, "admin-ui", now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after entry: %v, want ErrSkip", err)
	}
}
