// Package bounce takes in Amazon SES's reports of messages it accepted
// that later bounced or were marked as spam, and feeds them into the
// failed-message alert (NOT-9).
//
// SES publishes each report to an SNS topic, which posts it to Lineup
// over HTTPS. Verifier checks that a post really came from SNS for that
// topic; Parse reads the SES report inside it; Apply marks the outbox
// row it names and, for a permanent bounce or a complaint, stops email
// to that person. flow.Sweep then raises the alert.
//
// Reports name addresses. Lineup never stores or logs them: Apply only
// compares them with the person's current address.
package bounce

import (
	"encoding/json"
	"errors"
	"strings"
)

// Kinds of report, as kept in outbox.report.
const (
	Bounce     = "bounce"      // permanent: the address refuses mail
	SoftBounce = "soft-bounce" // transient or undetermined: this message only
	Complaint  = "complaint"   // the recipient marked it as spam
)

// Report is one SES bounce or complaint.
type Report struct {
	MessageID string // SES's message ID, as the outbox keeps it
	Kind      string // Bounce, SoftBounce or Complaint
	// SubType is SES's bounce subtype or complaint feedback type, such
	// as "General", "Suppressed" or "abuse": for the log, never an
	// address.
	SubType string
	// recipients are the addresses reported. Only Apply reads them, to
	// check the person still has that address; they are never kept.
	recipients []string
}

// ErrIgnored is returned for a report that isn't a bounce or a
// complaint, such as a delivery notice.
var ErrIgnored = errors.New("bounce: not a bounce or complaint")

type sesMessage struct {
	NotificationType string `json:"notificationType"` // identity notifications
	EventType        string `json:"eventType"`        // event publishing
	Mail             struct {
		MessageID string `json:"messageId"`
	} `json:"mail"`
	Bounce *struct {
		BounceType        string `json:"bounceType"`
		BounceSubType     string `json:"bounceSubType"`
		BouncedRecipients []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"bouncedRecipients"`
	} `json:"bounce"`
	Complaint *struct {
		FeedbackType         string `json:"complaintFeedbackType"`
		ComplainedRecipients []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"complainedRecipients"`
	} `json:"complaint"`
}

// Parse reads an SES report: the Message of an SNS notification.
func Parse(msg string) (Report, error) {
	var m sesMessage
	if err := json.Unmarshal([]byte(msg), &m); err != nil {
		return Report{}, errors.New("bounce: report is not JSON")
	}
	typ := m.NotificationType
	if typ == "" {
		typ = m.EventType
	}
	r := Report{MessageID: strings.TrimSpace(m.Mail.MessageID)}
	switch typ {
	case "Bounce":
		if m.Bounce == nil {
			return Report{}, errors.New("bounce: bounce report without bounce")
		}
		r.Kind = SoftBounce
		if m.Bounce.BounceType == "Permanent" {
			r.Kind = Bounce
		}
		r.SubType = m.Bounce.BounceSubType
		for _, b := range m.Bounce.BouncedRecipients {
			r.recipients = append(r.recipients, b.EmailAddress)
		}
	case "Complaint":
		if m.Complaint == nil {
			return Report{}, errors.New("bounce: complaint report without complaint")
		}
		r.Kind = Complaint
		r.SubType = m.Complaint.FeedbackType
		for _, c := range m.Complaint.ComplainedRecipients {
			r.recipients = append(r.recipients, c.EmailAddress)
		}
	default:
		return Report{}, ErrIgnored
	}
	if r.MessageID == "" {
		return Report{}, errors.New("bounce: report names no message")
	}
	// Subtypes are short words from SES; anything else isn't logged.
	if len(r.SubType) > 40 || strings.ContainsAny(r.SubType, "@ \t\r\n") {
		r.SubType = "other"
	}
	return r, nil
}
