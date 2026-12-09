package bounce_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/bounce"
	"github.com/sfdeloach/lineup/internal/bounce/snstest"
)

var at = time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)

func verifier(s *snstest.SNS) *bounce.Verifier {
	return &bounce.Verifier{TopicARN: snstest.Topic, Client: s.Client(), Roots: s.Roots,
		Now: func() time.Time { return at }}
}

func reason(err error) string {
	if r, ok := errors.AsType[*bounce.Rejected](err); ok {
		return r.Reason
	}
	if err == nil {
		return ""
	}
	return "error: " + err.Error()
}

// NOT-9: only a post signed by SNS, for our topic, recent, is accepted.
func TestVerify(t *testing.T) {
	ctx := context.Background()
	s := snstest.New(t)
	v := verifier(s)
	good := s.Notification(`{"notificationType":"Bounce"}`, at.Add(-time.Minute))
	if err := v.Verify(ctx, good); err != nil {
		t.Fatalf("good notification: %v", err)
	}
	withSubject := good
	withSubject.Subject = "Amazon SES Email Event Notification"
	s.Sign(&withSubject)
	if err := v.Verify(ctx, withSubject); err != nil {
		t.Errorf("with a subject: %v", err)
	}
	if err := v.Verify(ctx, s.Confirmation(at)); err != nil {
		t.Errorf("confirmation: %v", err)
	}

	cases := map[string]struct {
		change func(*bounce.Envelope)
		resign bool
		want   string
	}{
		"message altered":      {func(e *bounce.Envelope) { e.Message = `{"notificationType":"Complaint"}` }, false, "signature"},
		"subject added":        {func(e *bounce.Envelope) { e.Subject = "x" }, false, "signature"},
		"signature not base64": {func(e *bounce.Envelope) { e.Signature = "!!" }, false, "signature"},
		"other topic":          {func(e *bounce.Envelope) { e.TopicArn = strings.Replace(e.TopicArn, "lineup-test", "other", 1) }, true, "topic"},
		"version 1":            {func(e *bounce.Envelope) { e.SignatureVersion = "1" }, false, "signature-version"},
		"unknown type":         {func(e *bounce.Envelope) { e.Type = "Other" }, true, "type"},
		"stale":                {func(e *bounce.Envelope) { e.Timestamp = at.Add(-61 * time.Minute).Format(time.RFC3339) }, true, "stale"},
		"future":               {func(e *bounce.Envelope) { e.Timestamp = at.Add(61 * time.Minute).Format(time.RFC3339) }, true, "stale"},
		"bad timestamp":        {func(e *bounce.Envelope) { e.Timestamp = "yesterday" }, true, "timestamp"},
	}
	for _, u := range []string{
		"http://" + snstest.Host + "/c.pem",
		"https://" + snstest.Host + ".evil.example/c.pem",
		"https://sns.us-east-1.amazonaws.com.evil.example/c.pem",
		"https://evil.example/sns.us-east-1.amazonaws.com/c.pem",
		"https://sns.us-west-2.amazonaws.com/c.pem", // another region than the topic's
		"https://" + snstest.Host + ":8443/c.pem",
		"https://user@" + snstest.Host + "/c.pem",
		"https://" + snstest.Host + "/c.txt",
		"https://xsns.us-east-1.amazonaws.com/c.pem",
	} {
		cases["cert URL "+u] = struct {
			change func(*bounce.Envelope)
			resign bool
			want   string
		}{func(e *bounce.Envelope) { e.SigningCertURL = u }, false, "cert-url"}
	}
	for name, c := range cases {
		e := good
		if c.resign {
			c.change(&e)
			s.Sign(&e)
			c.change(&e) // Sign resets the version and certificate URL
		} else {
			c.change(&e)
		}
		if got := reason(v.Verify(ctx, e)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}

	// Another authority's certificate on the right host: not trusted.
	other := snstest.New(t)
	v2 := &bounce.Verifier{TopicARN: snstest.Topic, Client: other.Client(), Roots: s.Roots, Now: v.Now}
	if got := reason(v2.Verify(ctx, other.Notification("{}", at))); got != "cert" {
		t.Errorf("untrusted chain: %q", got)
	}
	// Signed by another key, with our certificate: refused.
	if got := reason(v.Verify(ctx, other.Notification("{}", at))); got != "signature" {
		t.Errorf("other key: %q", got)
	}

	// The certificate is fetched once and cached.
	n := 0
	for _, p := range s.Paths() {
		if strings.HasSuffix(p, ".pem") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("certificate fetched %d times, want 1", n)
	}

	// No topic configured: nothing is accepted.
	if err := (&bounce.Verifier{}).Verify(ctx, good); err == nil {
		t.Error("verified with no topic")
	}
}

func TestConfirm(t *testing.T) {
	ctx := context.Background()
	s := snstest.New(t)
	v := verifier(s)
	c := s.Confirmation(at)
	if err := v.Confirm(ctx, c); err != nil {
		t.Fatal(err)
	}
	var confirmed bool
	for _, p := range s.Paths() {
		confirmed = confirmed || strings.Contains(p, "Action=ConfirmSubscription")
	}
	if !confirmed {
		t.Errorf("SubscribeURL not opened: %v", s.Paths())
	}
	c.SubscribeURL = "https://evil.example/?Action=ConfirmSubscription"
	if got := reason(v.Confirm(ctx, c)); got != "subscribe-url" {
		t.Errorf("other host: %q", got)
	}
	c.SubscribeURL = "https://" + snstest.Host + "/missing"
	if err := v.Confirm(ctx, c); err == nil || strings.Contains(err.Error(), "missing") {
		t.Errorf("failed confirmation: %v (must fail without the URL)", err)
	}
	if got := reason(v.Confirm(ctx, s.Notification("{}", at))); got != "type" {
		t.Errorf("notification: %q", got)
	}
}

func TestValidTopic(t *testing.T) {
	for arn, want := range map[string]bool{
		snstest.Topic:                        true,
		"":                                   false,
		"lineup-test":                        false,
		"arn:aws:s3:::bucket":                false,
		"arn:aws:sns:us-east-1:000000000000": false,
		snstest.Topic + ":subscription-id":   false,
	} {
		if got := bounce.ValidTopic(arn); got != want {
			t.Errorf("%q: %v", arn, got)
		}
	}
}
