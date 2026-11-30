package notice_test

import (
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/notice"
)

// OFF-8: the man marked unavailable is told what it released, with no
// links.
func TestRenderUnavailableEmail(t *testing.T) {
	n := sample(notice.KindUnavailable)
	n.ConfirmURL, n.ReleaseURL, n.GuideURL = "", "", ""
	n.AwayDates, n.AwayServices = "Sun Jan 3, 2027 to Sun Jan 31, 2027", "1st and 2nd service"
	n.Released = []notice.Item{{When: "Sunday, January 3, 2027, 9:30 am", Service: "1st service", Position: "Lakeside 1 (L1)"}}
	n.LeftStandby = []notice.Item{{When: "Sunday, January 3, 2027, 11:00 am", Service: "2nd service"}}
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "unavailable.subject", m.Subject+"\n")
	golden(t, "unavailable.txt", m.Text)
	golden(t, "unavailable.html", m.HTML)
	for _, w := range []string{"marked you", "Sun Jan 3, 2027 to Sun Jan 31, 2027, 1st and 2nd service",
		"Lakeside 1 (L1)", "no longer on standby", "11:00 am", "no longer work"} {
		if !strings.Contains(m.Text, w) || !strings.Contains(m.HTML, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(m.Text, "/a/") || strings.Contains(m.HTML, "/a/") {
		t.Error("carries an action link")
	}

	// Standby only: no positions paragraph.
	n.Released = nil
	m, err = notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.Text, "no longer scheduled") || !strings.Contains(m.Text, "no longer on standby") {
		t.Errorf("standby only:\n%s", m.Text)
	}
}

// CRC-7: a position opened after the deadline by unavailability says so.
func TestRenderLateUnavailable(t *testing.T) {
	n := sample(notice.KindLate)
	n.ReleasedBy, n.Unavailable = "Deacon Baker", true
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	w := "Deacon Baker has been marked unavailable, so his position is open after the deadline"
	if !strings.Contains(m.Text, w) || !strings.Contains(m.HTML, w) {
		t.Errorf("missing %q:\n%s", w, m.Text)
	}
}
