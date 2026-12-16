package outbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"regexp"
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
	// Auth is the server's credentials (SES's SMTP user), or nil for a
	// local test server. With Auth, Send refuses a server that doesn't
	// offer STARTTLS, unless Addr is on this machine (NFR-4).
	Auth smtp.Auth
	// TLS configures STARTTLS; nil means the system's roots and the
	// host of Addr. Tests set their own roots.
	TLS *tls.Config
	Now func() time.Time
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
	reply, err := sendMail(s.Addr, s.Auth, s.TLS, s.From.Address, m.To.Address, raw)
	if err != nil {
		return "", fmt.Errorf("smtp: %w", err)
	}
	return providerID(reply, id), nil
}

// sesReply is Amazon SES's answer to a message it accepts: "Ok" and its
// own message ID, which its bounce and complaint reports name (NOT-9).
var sesReply = regexp.MustCompile(`^Ok ([0-9A-Za-z-]+)$`)

// providerID is the ID a provider's reports will name: SES's own ID when
// the server's reply gives one, otherwise the Message-ID we sent.
func providerID(reply, msgID string) string {
	if m := sesReply.FindStringSubmatch(strings.TrimSpace(reply)); m != nil {
		return m[1]
	}
	return msgID
}

// ErrNoTLS means the server didn't offer STARTTLS, so the credentials
// weren't sent.
var ErrNoTLS = errors.New("the server offers no STARTTLS: refusing to send the SMTP credentials")

// sendMail is smtp.SendMail for one recipient, except that it returns the
// server's reply to the message, which smtp.SendMail discards. Like it,
// it uses STARTTLS when the server offers it, and Auth when given; unlike
// it, with Auth it refuses a server without STARTTLS unless the server is
// on this machine (as smtp.PlainAuth does), and it reports refused
// credentials without the server's text, which may quote the user.
func sendMail(addr string, a smtp.Auth, tlsConf *tls.Config, from, to string, msg []byte) (string, error) {
	if strings.ContainsAny(from+to, "\r\n") {
		return "", errors.New("line break in address")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	c, err := smtp.Dial(addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return "", err
	}
	secure := false
	if ok, _ := c.Extension("STARTTLS"); ok {
		conf := &tls.Config{ServerName: host}
		if tlsConf != nil {
			conf = tlsConf.Clone()
			if conf.ServerName == "" {
				conf.ServerName = host
			}
		}
		if err := c.StartTLS(conf); err != nil {
			return "", err
		}
		secure = true
	}
	if a != nil {
		if !secure && !loopback(host) {
			return "", ErrNoTLS
		}
		if ok, _ := c.Extension("AUTH"); !ok {
			return "", errors.New("server doesn't support AUTH")
		}
		if err := c.Auth(a); err != nil {
			var te *textproto.Error
			if errors.As(err, &te) {
				return "", fmt.Errorf("the server refused the SMTP credentials (%d)", te.Code)
			}
			return "", fmt.Errorf("smtp auth: %w", err) // net/smtp's own, never the user
		}
	}
	if err := c.Mail(from); err != nil {
		return "", err
	}
	if err := c.Rcpt(to); err != nil {
		return "", err
	}
	// DATA by hand, through the client's text connection, to read the
	// final reply.
	id, err := c.Text.Cmd("DATA")
	if err != nil {
		return "", err
	}
	c.Text.StartResponse(id)
	_, _, err = c.Text.ReadResponse(354)
	c.Text.EndResponse(id)
	if err != nil {
		return "", err
	}
	w := c.Text.DotWriter()
	if _, err := w.Write(msg); err != nil {
		w.Close()
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	_, reply, err := c.Text.ReadResponse(250)
	if err != nil {
		return "", err
	}
	c.Quit()
	return reply, nil
}

// loopback reports whether host is this machine, where credentials
// never cross a network.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
// HTML) to its one recipient. A message with attachments is wrapped in
// multipart/mixed, with each file base64-encoded after the text.
func BuildMIME(from, replyTo mail.Address, m Message, msgID string, date time.Time) ([]byte, error) {
	if m.To.Address == "" || from.Address == "" {
		return nil, errors.New("smtp: from and to are required")
	}
	if strings.ContainsAny(m.Subject+msgID, "\r\n") {
		return nil, errors.New("smtp: line break in header")
	}
	for _, a := range m.Attachments {
		if a.Name == "" || strings.ContainsAny(a.Name+a.Type, "\r\n\"") || strings.ContainsAny(a.Name, "/\\") {
			return nil, fmt.Errorf("smtp: bad attachment name or type %q", a.Name)
		}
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
	ctype := `multipart/alternative; boundary="` + mw.Boundary() + `"`

	if len(m.Attachments) > 0 {
		var mixed bytes.Buffer
		xw := multipart.NewWriter(&mixed)
		pw, err := xw.CreatePart(textproto.MIMEHeader{"Content-Type": {ctype}})
		if err != nil {
			return nil, err
		}
		if _, err := pw.Write(body.Bytes()); err != nil {
			return nil, err
		}
		for _, a := range m.Attachments {
			typ := a.Type
			if typ == "" {
				typ = "application/octet-stream"
			}
			pw, err := xw.CreatePart(textproto.MIMEHeader{
				"Content-Type":              {mime.FormatMediaType(strings.SplitN(typ, ";", 2)[0], params(typ, "name", a.Name))},
				"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": a.Name})},
				"Content-Transfer-Encoding": {"base64"},
			})
			if err != nil {
				return nil, err
			}
			if err := writeBase64(pw, a.Data); err != nil {
				return nil, err
			}
		}
		if err := xw.Close(); err != nil {
			return nil, err
		}
		body = mixed
		ctype = `multipart/mixed; boundary="` + xw.Boundary() + `"`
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
	h("Content-Type", ctype)
	b.WriteString("\r\n")
	b.Write(body.Bytes())
	return b.Bytes(), nil
}

// params is a media type's parameters plus one more.
func params(typ, key, value string) map[string]string {
	_, ps, err := mime.ParseMediaType(typ)
	if err != nil || ps == nil {
		ps = map[string]string{}
	}
	ps[key] = value
	return ps
}

// writeBase64 writes data base64-encoded in lines of 76 characters
// (RFC 2045).
func writeBase64(w io.Writer, data []byte) error {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		if _, err := io.WriteString(w, enc[:76]+"\r\n"); err != nil {
			return err
		}
		enc = enc[76:]
	}
	_, err := io.WriteString(w, enc+"\r\n")
	return err
}
