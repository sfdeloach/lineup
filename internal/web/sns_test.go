package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/bounce"
	"github.com/sfdeloach/lineup/internal/bounce/snstest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/logging"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/web"
)

func post(h http.Handler, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/sns/ses", bytes.NewReader(body))
	r.Header.Set("Content-Type", "text/plain; charset=UTF-8") // as SNS sends it
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func envelope(t *testing.T, e bounce.Envelope) []byte {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// NOT-9: SNS posts SES's reports to /sns/ses. A signed confirmation is
// accepted; a signed bounce marks its message, and the next sweep raises
// the alert; anything unsigned or altered is refused; nothing logged
// holds an address.
func TestSESReports(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	sns := snstest.New(t)
	var logs bytes.Buffer
	s := &web.Server{TOTP: testTOTP, DB: f.d, Now: func() time.Time { return now }, Log: logging.New(&logs),
		Bounces: &bounce.Verifier{TopicARN: snstest.Topic, Client: sns.Client(), Roots: sns.Roots,
			Now: func() time.Time { return now }}}
	h := s.Handler()

	if rec := post(h, envelope(t, sns.Confirmation(now))); rec.Code != http.StatusNoContent {
		t.Fatalf("confirmation: %d %s", rec.Code, rec.Body)
	}
	var confirmed bool
	for _, p := range sns.Paths() {
		confirmed = confirmed || strings.Contains(p, "Action=ConfirmSubscription")
	}
	if !confirmed {
		t.Error("subscription not confirmed")
	}

	able, _ := officer.ByName(ctx, f.d, "Elder Able")
	if _, err := outbox.Enqueue(ctx, f.d, outbox.Item{SendKey: "test:1", Kind: "assigned", To: person.OfficerRef(able.ID)}, now); err != nil {
		t.Fatal(err)
	}
	f.d.Exec(`UPDATE outbox SET status = 'sent', provider_message_id = '0100018c-web-0001-000000' WHERE send_key = 'test:1'`)
	report := fmt.Sprintf(`{"notificationType":"Bounce","bounce":{"bounceType":"Permanent","bounceSubType":"General",
		"bouncedRecipients":[{"emailAddress":%q,"diagnosticCode":"smtp; 550 %s unknown"}]},
		"mail":{"messageId":"0100018c-web-0001-000000","destination":[%q]}}`, able.Email, able.Email, able.Email)
	signed := sns.Notification(report, now.Add(-time.Minute))

	// Altered after signing: refused, and nothing recorded.
	altered := signed
	altered.Message = strings.Replace(report, "Permanent", "Transient", 1)
	if rec := post(h, envelope(t, altered)); rec.Code != http.StatusBadRequest {
		t.Errorf("altered: %d", rec.Code)
	}
	for name, body := range map[string][]byte{
		"not json": []byte("hello"),
		"unsigned": []byte(`{"Type":"Notification","TopicArn":"` + snstest.Topic + `","Message":"{}"}`),
		"too big":  bytes.Repeat([]byte("x"), 300<<10),
	} {
		if rec := post(h, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	var n int
	f.d.QueryRow(`SELECT count(*) FROM outbox WHERE report IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatal("a refused post was recorded")
	}

	if rec := post(h, envelope(t, signed)); rec.Code != http.StatusNoContent {
		t.Fatalf("bounce: %d %s", rec.Code, rec.Body)
	}
	if rec := post(h, envelope(t, signed)); rec.Code != http.StatusNoContent { // SNS retries: harmless
		t.Fatalf("repeat: %d %s", rec.Code, rec.Body)
	}
	if o, _ := officer.Get(ctx, f.d, able.ID); o.EmailStopped != "bounce" {
		t.Errorf("email not stopped: %+v", o)
	}
	unmatched := sns.Notification(strings.ReplaceAll(report, "0100018c-web-0001-000000", "0100018c-nobody-000000"), now)
	if rec := post(h, envelope(t, unmatched)); rec.Code != http.StatusNoContent {
		t.Errorf("unmatched: %d", rec.Code)
	}
	delivery := sns.Notification(`{"notificationType":"Delivery","mail":{"messageId":"m"}}`, now)
	if rec := post(h, envelope(t, delivery)); rec.Code != http.StatusNoContent {
		t.Errorf("delivery: %d", rec.Code)
	}

	if err := flow.Sweep(f.d, nil)(ctx, now); err != nil {
		t.Fatal(err)
	}
	as, _ := alert.Open(ctx, f.d)
	var found bool
	for _, a := range as {
		found = found || a.Kind == alert.SendFailed && strings.Contains(a.Message, "Elder Able (") &&
			strings.Contains(a.Message, "bounced") && !strings.Contains(a.Message, "@")
	}
	if !found {
		t.Errorf("no bounce alert: %+v", as)
	}

	// GET opens nothing (ACC-5).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/sns/ses", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}

	out := logs.String()
	for _, want := range []string{"subscription confirmed", "post refused", "reason=signature", "reason=json",
		"report recorded", "repeat=true", "email_stopped=true", "matched no message", "ignored"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "@") || strings.Contains(out, "test-token") || strings.Contains(out, "0100018c") {
		t.Errorf("log holds an address, token or message ID:\n%s", out)
	}
}

// Off unless a topic is configured.
func TestSESReportsOff(t *testing.T) {
	f := newFx(t)
	s := &web.Server{TOTP: testTOTP, DB: f.d, Log: slog.New(slog.DiscardHandler)}
	if rec := post(s.Handler(), []byte("{}")); rec.Code != http.StatusNotFound {
		t.Errorf("off: %d", rec.Code)
	}
}
