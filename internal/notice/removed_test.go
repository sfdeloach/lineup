package notice_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
)

// GEN-6: a man the administrator removes is told plainly, with no links.
func TestRenderRemovedEmail(t *testing.T) {
	n := sample(notice.KindRemoved)
	n.ConfirmURL, n.ReleaseURL, n.GuideURL = "", "", ""
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "removed.subject", m.Subject+"\n")
	golden(t, "removed.txt", m.Text)
	golden(t, "removed.html", m.HTML)
	for _, want := range []string{"Lakeside 1", "no longer need to serve", "this email"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(m.Text, "/a/") || strings.Contains(m.HTML, "/a/") || strings.Contains(m.Text, "rotation") {
		t.Error("carries an action link or the rotation line")
	}
}

// The removed notice goes to one man who was told of his position, and
// is skipped once he serves in the service again (NOT-6, GEN-6).
func TestComposerRemoved(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.d.Exec(`UPDATE services SET status = 'published'`)
	l1 := f.at(t, 0, "L1")
	man := l1.OfficerID
	f.queued(t, l1)
	f.d.Exec(`UPDATE outbox SET status = 'sent'`)
	tx, _ := f.d.BeginTx(ctx, nil)
	if _, err := lineup.Remove(ctx, tx, l1.ID, "admin-ui"); err != nil {
		t.Fatal(err)
	}
	if _, err := notice.EnqueueRemoved(ctx, tx, l1.ID, man, now); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	its, _ := outbox.List(ctx, f.d)
	it := its[len(its)-1]
	if it.Kind != notice.KindRemoved || it.To.ID != man {
		t.Fatalf("item: %+v", it)
	}
	m, err := f.render(t, it, now)
	if err != nil || !strings.Contains(m.Text, "no longer need to serve") {
		t.Fatalf("render: %v\n%s", err, m.Text)
	}
	noContacts(t, m)
	f.d.Exec(`UPDATE assignments SET state = 'assigned', officer_id = ? WHERE id = ?`, man, l1.ID)
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("serving again: %v, want skip", err)
	}
}
