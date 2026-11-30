package notice_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// CRC-7, NOT-6: a release after the deadline goes to the administrator
// and the day-of lead, one message each, names only.
func TestLateReleaseNotice(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	w7 := f.at(t, 0, "W7")
	baker := w7.OfficerID
	if _, err := f.d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL WHERE id = ?`, w7.ID); err != nil {
		t.Fatal(err)
	}
	f.joinStandby(t, 0, "Deacon Norris", now)
	n, err := notice.EnqueueLate(ctx, f.d, w7.ID, baker, 5, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("queued %d, want 2 (administrator, lead)", n)
	}
	able := person.OfficerRef(f.officerID(t, "Elder Able"))
	it := f.item(t, "late-release:5:"+able.String())
	m, err := f.render(t, it, deadline)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "late-release.subject", m.Subject+"\n")
	golden(t, "late-release.txt", m.Text)
	golden(t, "late-release.html", m.HTML)
	noContacts(t, m)
	if len(linkRE(m.Text)) != 0 {
		t.Error("late-release notice has action links")
	}
	starts, _ := f.ss[0].StartsAt()
	if _, err := f.render(t, it, starts); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after the start: err = %v, want ErrSkip", err)
	}
}
