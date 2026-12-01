package notice_test

import (
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/person"
)

// NFR-10, NOT-6: the daily alert email lists each open alert, to one
// administrator.
func TestRenderAlertDigestEmail(t *testing.T) {
	n := notice.Notice{Kind: notice.KindAlertDigest, To: person.Person{Name: "Admin Avery", Email: "admin.avery@example.org"},
		AlertsURL: "http://localhost:8080/admin/alerts",
		Alerts: []notice.AlertLine{{When: "Wed Dec 23, 3:00 pm", Message: "Sun Jan 3, 2027, morning service 1: the publish ran 3 hours late."},
			{When: "Thu Dec 24, 8:00 am", Message: "2 emails could not be sent: Elder Able (his position, Sun Jan 3)."}}}
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "alert-digest.subject", m.Subject+"\n")
	golden(t, "alert-digest.txt", m.Text)
	golden(t, "alert-digest.html", m.HTML)
	for _, a := range n.Alerts {
		if !strings.Contains(m.Text, a.Message) || !strings.Contains(m.HTML, a.Message) {
			t.Errorf("missing %q", a.Message)
		}
	}
}

// NOT-9: each kind has words for the failed-send alert.
func TestWhatNamesEveryKind(t *testing.T) {
	for _, k := range []string{notice.KindAssigned, notice.KindReminder, notice.KindReleased, notice.KindStandbyInvite,
		notice.KindStandbyJoined, notice.KindOffer, notice.KindClaimed, notice.KindLate, notice.KindSummary,
		notice.KindPublished, notice.KindFrozen, notice.KindCancelled, notice.KindUnavailable, notice.KindEveningMissing,
		notice.KindEveningDropped, notice.KindRemoved, notice.KindEveningChanged, notice.KindAlertDigest} {
		if notice.What(k) == k {
			t.Errorf("%s has no words", k)
		}
	}
}
