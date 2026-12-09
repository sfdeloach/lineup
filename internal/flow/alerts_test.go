package flow_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/bounce"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

func sweepAt(t *testing.T, d *sql.DB, at time.Time) {
	t.Helper()
	if err := flow.Sweep(d, nil)(context.Background(), at); err != nil {
		t.Fatal(err)
	}
}

func openOf(t *testing.T, d *sql.DB, kind string) []alert.Alert {
	t.Helper()
	as, err := alert.Open(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	var out []alert.Alert
	for _, a := range as {
		if a.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// NOT-9, ACC-7: messages that fail for good raise one alert per sweep
// that finds them, naming the recipient and what it was about, never an
// address or the error text.
func TestFailedSendsAlerted(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	l1 := f.at(t, 0, "L1")
	if _, err := notice.EnqueueAssigned(ctx, f.d, l1, now); err != nil {
		t.Fatal(err)
	}
	if _, err := notice.EnqueueDay(ctx, f.d, notice.KindSummary, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	f.d.Exec(`UPDATE outbox SET status = 'failed', last_error = '550 elder.able@example.org: mailbox unavailable'`)
	sweepAt(t, f.d, now)
	as := openOf(t, f.d, alert.SendFailed)
	if len(as) != 1 {
		t.Fatalf("alerts: %+v", as)
	}
	m := as[0].Message
	for _, want := range []string{"2 emails could not be sent", l1.Name + " (his position, Sun Jan 3)", "(the deadline summary, Sun Jan 3)"} {
		if !strings.Contains(m, want) {
			t.Errorf("message %q missing %q", m, want)
		}
	}
	if strings.Contains(m, "@") || strings.Contains(m, "550") {
		t.Errorf("message shows an address or the error: %q", m)
	}
	sweepAt(t, f.d, now.Add(time.Minute))
	if as := openOf(t, f.d, alert.SendFailed); len(as) != 1 {
		t.Errorf("alerted again: %+v", as)
	}
	// A later failure gets its own alert.
	f.d.Exec(`UPDATE outbox SET status = 'queued', alerted_at = NULL WHERE id = (SELECT max(id) FROM outbox)`)
	f.d.Exec(`UPDATE outbox SET status = 'failed' WHERE id = (SELECT max(id) FROM outbox)`)
	sweepAt(t, f.d, now.Add(2*time.Minute))
	if as := openOf(t, f.d, alert.SendFailed); len(as) != 2 || !strings.HasPrefix(as[1].Message, "1 email could not") {
		t.Errorf("second batch: %+v", as)
	}
}

func digests(t *testing.T, d *sql.DB) []outbox.Item {
	t.Helper()
	its, _ := outbox.List(context.Background(), d)
	var out []outbox.Item
	for _, it := range its {
		if it.Kind == notice.KindAlertDigest {
			out = append(out, it)
		}
	}
	return out
}

// NFR-10: each administrator is emailed the open alerts once a day at
// alert_digest_at; alerts raised after it wait for the next day; a day
// with none sends nothing; an email whose alerts were all seen by send
// time is skipped.
func TestAlertDigest(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	alert.Raise(ctx, d, "a", alert.JobLate, "The publish ran late.", eastern("2026-12-23 15:00"))
	sweepAt(t, d, eastern("2026-12-24 06:59"))
	if n := len(digests(t, d)); n != 0 {
		t.Fatalf("%d before the time", n)
	}
	sweepAt(t, d, eastern("2026-12-24 07:00"))
	ds := digests(t, d)
	if len(ds) == 0 || !strings.HasPrefix(ds[0].SendKey, "alert-digest:2026-12-24:") {
		t.Fatalf("digests: %+v", ds)
	}
	n := len(ds)
	alert.Raise(ctx, d, "b", alert.Evening, "An evening service needs entering.", eastern("2026-12-24 08:00"))
	sweepAt(t, d, eastern("2026-12-24 09:00"))
	if len(digests(t, d)) != n {
		t.Error("a second email the same day")
	}
	// Down at 7:00 the next day: it goes when Lineup is back, with only
	// the alert not yet emailed.
	sweepAt(t, d, eastern("2026-12-25 10:00"))
	ds = digests(t, d)
	if len(ds) != 2*n || !strings.Contains(string(ds[n].Payload), `"alert_ids":[2]`) {
		t.Fatalf("next day: %+v", ds)
	}
	c := notice.Composer{BaseURL: "http://localhost:8080", Now: func() time.Time { return eastern("2026-12-25 10:01") }}
	tx, _ := d.BeginTx(ctx, nil)
	m, err := c.Render(ctx, tx, ds[n])
	tx.Rollback()
	if err != nil || !strings.Contains(m.Text, "An evening service needs entering.") || strings.Contains(m.Text, "publish ran late") ||
		!strings.Contains(m.Text, "/admin/alerts") {
		t.Fatalf("render: %v\n%s", err, m.Text)
	}
	as, _ := alert.Open(ctx, d)
	for _, a := range as {
		alert.Ack(ctx, d, a.ID, "admin-ui", eastern("2026-12-25 10:02"))
	}
	tx, _ = d.BeginTx(ctx, nil)
	_, err = c.Render(ctx, tx, ds[n])
	tx.Rollback()
	if err == nil || !strings.Contains(err.Error(), "seen") {
		t.Errorf("all seen: %v, want skip", err)
	}
	// A quiet day sends nothing.
	sweepAt(t, d, eastern("2026-12-26 07:00"))
	if len(digests(t, d)) != 2*n {
		t.Error("an email with no alerts")
	}
}

// sesReport is an SES report of kind for a message, naming the address.
func sesReport(t *testing.T, kind, msgID, email string) bounce.Report {
	t.Helper()
	var s string
	switch kind {
	case "Permanent", "Transient":
		s = fmt.Sprintf(`{"notificationType":"Bounce","bounce":{"bounceType":%q,"bounceSubType":"General",
			"bouncedRecipients":[{"emailAddress":%q}]},"mail":{"messageId":%q}}`, kind, email, msgID)
	default:
		s = fmt.Sprintf(`{"notificationType":"Complaint","complaint":{"complaintFeedbackType":"abuse",
			"complainedRecipients":[{"emailAddress":%q}]},"mail":{"messageId":%q}}`, email, msgID)
	}
	r, err := bounce.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// NOT-9, ACC-7: messages SES reports as bounced or marked as spam raise
// the same alert, saying what happened, never the address. Later
// messages to a stopped person fail without being sent and are alerted
// too; the alert reaches the daily digest.
func TestReportsAlerted(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	l1, l2 := f.at(t, 0, "L1"), f.at(t, 0, "L2")
	for _, a := range []lineup.Assignment{l1, l2} {
		if _, err := notice.EnqueueAssigned(ctx, f.d, a, now); err != nil {
			t.Fatal(err)
		}
	}
	its, _ := outbox.List(ctx, f.d)
	ids := map[int64]string{}
	for _, it := range its {
		id := fmt.Sprintf("0100018c-test-%d-000000", it.ID)
		f.d.Exec(`UPDATE outbox SET status = 'sent', provider_message_id = ? WHERE id = ?`, id, it.ID)
		ids[it.To.ID] = id
	}
	o1, _ := officer.Get(ctx, f.d, l1.OfficerID)
	o2, _ := officer.Get(ctx, f.d, l2.OfficerID)
	if _, err := bounce.Apply(ctx, f.d, sesReport(t, "Permanent", ids[o1.ID], o1.Email), now); err != nil {
		t.Fatal(err)
	}
	if _, err := bounce.Apply(ctx, f.d, sesReport(t, "Transient", ids[o2.ID], o2.Email), now); err != nil {
		t.Fatal(err)
	}
	sweepAt(t, f.d, now)
	as := openOf(t, f.d, alert.SendFailed)
	if len(as) != 1 {
		t.Fatalf("alerts: %+v", as)
	}
	m := as[0].Message
	for _, want := range []string{
		"2 emails did not reach their recipients",
		l1.Name + " (his position, Sun Jan 3): bounced, the address refuses mail",
		l2.Name + " (his position, Sun Jan 3): not delivered",
		"Email is stopped to anyone whose address bounced",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("message %q missing %q", m, want)
		}
	}
	if strings.Contains(m, "@") {
		t.Errorf("message shows an address: %q", m)
	}

	// The next message to the stopped man fails without being sent.
	if _, err := outbox.Enqueue(ctx, f.d, outbox.Item{SendKey: "test:next", Kind: notice.KindAssigned, To: person.OfficerRef(o1.ID),
		Payload: []byte(fmt.Sprintf(`{"assignment_id":%d}`, l1.ID))}, now); err != nil {
		t.Fatal(err)
	}
	sender := &countSender{}
	w := outbox.Worker{DB: f.d, Renderer: notice.Composer{BaseURL: "http://localhost:8080", Now: func() time.Time { return now }},
		Senders: map[string]outbox.Sender{outbox.Email: sender}, Now: func() time.Time { return now }}
	st, err := w.RunOnce(ctx)
	if err != nil || st.Failed != 1 || sender.to[o1.Email] {
		t.Fatalf("run: %+v, %v, sent to %v", st, err, sender.to)
	}
	sweepAt(t, f.d, now.Add(time.Minute))
	as = openOf(t, f.d, alert.SendFailed)
	if len(as) != 2 || !strings.Contains(as[1].Message, "1 email did not reach its recipient: "+l1.Name+
		" (his position, Sun Jan 3): email to them is stopped") {
		t.Fatalf("stopped alert: %+v", as)
	}

	// The digest lists both alerts.
	sweepAt(t, f.d, now.Add(24*time.Hour))
	var listed bool
	for _, d := range digests(t, f.d) {
		listed = listed || strings.Contains(string(d.Payload), fmt.Sprintf(`"alert_ids":[%d,%d]`, as[0].ID, as[1].ID))
	}
	if !listed {
		t.Errorf("digest doesn't list the alerts: %+v", digests(t, f.d))
	}
}

// countSender records whom it was asked to send to.
type countSender struct{ to map[string]bool }

func (s *countSender) Send(_ context.Context, m outbox.Message) (string, error) {
	if s.to == nil {
		s.to = map[string]bool{}
	}
	s.to[m.To.Address] = true
	return "id", nil
}
