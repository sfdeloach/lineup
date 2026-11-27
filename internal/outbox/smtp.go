package outbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

// SMTPSender sends email through an SMTP server: Mailpit locally, a
// provider's SMTP endpoint later. Every message has exactly one
// recipient (NOT-6) and replies go to ReplyTo (NOT-7).
type SMTPSender struct {
	Addr    string       // host:port
	From    mail.Address // a church role address (NFR-6)
	ReplyTo mail.Address // an inbox someone reads (NOT-7); optional
	Auth    smtp.Auth    // nil for a local test server
	Now     func() time.Time
}

// Send delivers m and returns the Message-ID it was sent with.
func (s SMTPSender) Send(ctx context.Context, m Message) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	id, err := messageID(s.From.Address)
	if err != nil {
		return "", err
	}
	raw, err := BuildMIME(s.From, s.ReplyTo, m, id, now)
	if err != nil {
		return "", err
	}
	if err := smtp.SendMail(s.Addr, s.Auth, s.From.Address, []string{m.To.Address}, raw); err != nil {
		return "", fmt.Errorf("smtp: %w", err)
	}
	return id, nil
}

func messageID(from string) (string, error) {
	_, domain, ok := strings.Cut(from, "@")
	if !ok || domain == "" {
		return "", fmt.Errorf("smtp: bad from address %q", from)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "<" + hex.EncodeToString(b[:]) + "@" + domain + ">", nil
}

// BuildMIME writes m as a multipart/alternative email (plain text and
// HTML) to its one recipient.
func BuildMIME(from, replyTo mail.Address, m Message, msgID string, date time.Time) ([]byte, error) {
	if m.To.Address == "" || from.Address == "" {
		return nil, errors.New("smtp: from and to are required")
	}
	if strings.ContainsAny(m.Subject+msgID, "\r\n") {
		return nil, errors.New("smtp: line break in header")
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, part := range []struct{ ctype, content string }{
		{"text/plain; charset=utf-8", m.Text},
		{"text/html; charset=utf-8", m.HTML},
	} {
		if part.content == "" {
			continue
		}
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.ctype},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qw := quotedprintable.NewWriter(pw)
		if _, err := qw.Write([]byte(part.content)); err != nil {
			return nil, err
		}
		if err := qw.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from.String())
	h("To", m.To.String())
	if replyTo.Address != "" {
		h("Reply-To", replyTo.String())
	}
	h("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("Date", date.Format(time.RFC1123Z))
	h("Message-ID", msgID)
	h("MIME-Version", "1.0")
	h("Auto-Submitted", "auto-generated")
	h("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	b.WriteString("\r\n")
	b.Write(body.Bytes())
	return b.Bytes(), nil
}
