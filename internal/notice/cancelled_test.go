package notice_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
)

// CAL-5: a moved or cancelled service's notice says what happened, to
// the man serving or standing by, and carries no links.
func TestRenderCancelledEmail(t *testing.T) {
	moved := sample(notice.KindCancelled)
	moved.MovedTo = time.Date(2027, 1, 10, 0, 0, 0, 0, lineup.Zone)
	m, err := notice.RenderEmail(moved)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "service-cancelled.subject", m.Subject+"\n")
	golden(t, "service-cancelled.txt", m.Text)
	golden(t, "service-cancelled.html", m.HTML)
	if m.Subject != "Moved to Sun Jan 10: Communion, 1st service, Sun Jan 3" {
		t.Errorf("subject = %q", m.Subject)
	}

	cases := []struct {
		name    string
		edit    func(*notice.Notice)
		subject string
		want    []string
	}{
		{"cancelled", func(n *notice.Notice) {}, "Cancelled: Communion, 1st service, Sun Jan 3",
			[]string{"has been cancelled", "serving at Lakeside 1", "no longer work"}},
		{"new time", func(n *notice.Notice) { n.MovedTo = time.Date(2027, 1, 3, 0, 0, 0, 0, lineup.Zone) },
			"New time: Communion, 1st service, Sun Jan 3", []string{"new time on the same day", "new time is drawn up"}},
		{"standby", func(n *notice.Notice) { n.OnStandby = true }, "Cancelled: Communion, 1st service, Sun Jan 3",
			[]string{"on standby for it", "no longer need to stand by"}},
	}
	for _, tc := range cases {
		n := sample(notice.KindCancelled)
		n.ConfirmURL, n.ReleaseURL, n.GuideURL = "", "", ""
		tc.edit(&n)
		m, err := notice.RenderEmail(n)
		if err != nil {
			t.Fatal(err)
		}
		if m.Subject != tc.subject {
			t.Errorf("%s: subject %q", tc.name, m.Subject)
		}
		for _, w := range tc.want {
			if !strings.Contains(m.Text, w) || !strings.Contains(m.HTML, w) {
				t.Errorf("%s: missing %q", tc.name, w)
			}
		}
		if strings.Contains(m.Text, "/a/") || strings.Contains(m.HTML, "/a/") {
			t.Errorf("%s: carries an action link", tc.name)
		}
	}
}
