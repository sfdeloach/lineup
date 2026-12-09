package outbox_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/outbox"
)

var (
	from    = mail.Address{Name: "Lineup", Address: "lineup@example.org"}
	replyTo = mail.Address{Name: "Church Office", Address: "office@example.org"}
	msg     = outbox.Message{
		To:      mail.Address{Name: "Elder Able", Address: "elder.able@example.org"},
		Subject: "Communion Sun Jan 3, 1st service: Lakeside 1",
		Text:    "Elder Able,\n\nA line long enough that quoted-printable has to wrap it somewhere past seventy-six characters.\n",
		HTML:    "<p>Elder Able,</p><p>Tap <a href=\"http://localhost:8080/a/x\">here</a>.</p>",
	}
)

// parse reads a raw message and returns its headers and decoded parts
// by content type.
func parse(t *testing.T, raw []byte) (mail.Header, map[string]string) {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content type %q: %v", mt, err)
	}
	parts := map[string]string{}
	mr := multipart.NewReader(m.Body, params["boundary"])
	for {
		p, err := mr.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if p.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
			t.Errorf("part encoding %q", p.Header.Get("Content-Transfer-Encoding"))
		}
		b, err := io.ReadAll(quotedprintable.NewReader(p))
		if err != nil {
			t.Fatal(err)
		}
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		parts[ct] = strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	return m.Header, parts
}

// NOT-6, NOT-7: one recipient, no Cc or Bcc, replies to the office.
func TestBuildMIME(t *testing.T) {
	date := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	raw, err := outbox.BuildMIME(from, replyTo, msg, "<abc@example.org>", date)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Errorf("line %d is %d characters", i, len(line))
		}
		if strings.Contains(line, "\n") {
			t.Errorf("line %d has a bare LF", i)
		}
	}
	h, parts := parse(t, raw)
	to, err := h.AddressList("To")
	if err != nil || len(to) != 1 || to[0].Address != msg.To.Address {
		t.Errorf("To = %v (%v), want only %s", to, err, msg.To.Address)
	}
	for _, k := range []string{"Cc", "Bcc"} {
		if h.Get(k) != "" {
			t.Errorf("%s header present", k)
		}
	}
	if rt, _ := h.AddressList("Reply-To"); len(rt) != 1 || rt[0].Address != replyTo.Address {
		t.Errorf("Reply-To = %v", rt)
	}
	dec := new(mime.WordDecoder)
	if s, _ := dec.DecodeHeader(h.Get("Subject")); s != msg.Subject {
		t.Errorf("Subject = %q", s)
	}
	if h.Get("Message-ID") != "<abc@example.org>" || h.Get("Auto-Submitted") != "auto-generated" {
		t.Errorf("headers %v", h)
	}
	if parts["text/plain"] != msg.Text || parts["text/html"] != msg.HTML {
		t.Errorf("parts = %q", parts)
	}
}

func TestBuildMIMERejectsHeaderInjection(t *testing.T) {
	bad := msg
	bad.Subject = "Hello\r\nBcc: someone@example.org"
	if _, err := outbox.BuildMIME(from, replyTo, bad, "<a@example.org>", time.Now()); err == nil {
		t.Error("want error for line break in subject")
	}
}

// fakeSMTP is a minimal SMTP server that records what it receives.
type fakeSMTP struct {
	ln   net.Listener
	mu   sync.Mutex
	rcpt []string
	data []string
	// dataReply answers a message; "250 queued" when empty.
	dataReply string
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTP{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(line string) { fmt.Fprintf(c, "%s\r\n", line) }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 fake")
		case strings.HasPrefix(cmd, "MAIL FROM"):
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO"):
			s.mu.Lock()
			s.rcpt = append(s.rcpt, strings.TrimSpace(line[len("RCPT TO:"):]))
			s.mu.Unlock()
			say("250 ok")
		case cmd == "DATA":
			say("354 go ahead")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			s.mu.Lock()
			s.data = append(s.data, b.String())
			reply := s.dataReply
			s.mu.Unlock()
			if reply == "" {
				reply = "250 queued"
			}
			say(reply)
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func TestSMTPSenderSends(t *testing.T) {
	srv := newFakeSMTP(t)
	s := outbox.SMTPSender{Addr: srv.ln.Addr().String(), From: from, ReplyTo: replyTo}
	id, err := s.Send(context.Background(), msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.org>") {
		t.Errorf("message ID %q", id)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.rcpt) != 1 || srv.rcpt[0] != "<elder.able@example.org>" {
		t.Errorf("recipients %v, want exactly one", srv.rcpt)
	}
	h, _ := parse(t, []byte(srv.data[0]))
	if h.Get("Message-ID") != id {
		t.Errorf("sent Message-ID %q, returned %q", h.Get("Message-ID"), id)
	}
}

// NOT-9: SES answers a message with its own message ID, which its
// bounce and complaint reports name, so that is the ID kept. Any other
// reply (Mailpit's, say) leaves the Message-ID we sent.
func TestSMTPSenderKeepsProviderID(t *testing.T) {
	for _, c := range []struct{ reply, want string }{
		{"250 Ok 0100018c-0a1b2c3d-test-4e5f-000000", "0100018c-0a1b2c3d-test-4e5f-000000"},
		{"250 2.0.0 Ok: queued as AbC123", ""},
		{"250 Ok", ""},
		{"250 Ok two words", ""},
	} {
		srv := newFakeSMTP(t)
		srv.dataReply = c.reply
		id, err := outbox.SMTPSender{Addr: srv.ln.Addr().String(), From: from}.Send(context.Background(), msg)
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "" {
			h, _ := parse(t, []byte(srv.data[0]))
			c.want = h.Get("Message-ID")
		}
		if id != c.want {
			t.Errorf("reply %q: ID %q, want %q", c.reply, id, c.want)
		}
	}
}

func TestSMTPSenderReportsRefusal(t *testing.T) {
	srv := newFakeSMTP(t)
	srv.dataReply = "554 Message rejected"
	if _, err := (outbox.SMTPSender{Addr: srv.ln.Addr().String(), From: from}).Send(context.Background(), msg); err == nil {
		t.Error("want error for a refused message")
	}
}

func TestSMTPSenderReportsConnectionFailure(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listening
	s := outbox.SMTPSender{Addr: addr, From: from}
	if _, err := s.Send(context.Background(), msg); err == nil {
		t.Error("want error")
	}
}

// TestMailpit sends a real message to a local Mailpit and finds it
// through Mailpit's API. Opt in with, for example:
//
//	LINEUP_MAILPIT=localhost:1025 LINEUP_MAILPIT_API=http://localhost:8025 go test ./internal/outbox -run Mailpit
func TestMailpit(t *testing.T) {
	addr, api := os.Getenv("LINEUP_MAILPIT"), os.Getenv("LINEUP_MAILPIT_API")
	if addr == "" || api == "" {
		t.Skip("set LINEUP_MAILPIT and LINEUP_MAILPIT_API to run against Mailpit")
	}
	m := msg
	m.Subject = fmt.Sprintf("Lineup Mailpit test %d", time.Now().UnixNano())
	id, err := outbox.SMTPSender{Addr: addr, From: from, ReplyTo: replyTo}.Send(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}

	q := url.Values{"query": {fmt.Sprintf("subject:%q", m.Subject)}}
	var found struct {
		Messages []struct {
			MessageID string
			To        []struct{ Address string }
			Cc, Bcc   []struct{ Address string }
		} `json:"messages"`
	}
	for i := 0; i < 20 && len(found.Messages) == 0; i++ {
		resp, err := http.Get(api + "/api/v1/search?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(resp.Body).Decode(&found)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(found.Messages) == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if len(found.Messages) != 1 {
		t.Fatalf("Mailpit has %d matching messages, want 1", len(found.Messages))
	}
	got := found.Messages[0]
	if "<"+got.MessageID+">" != id {
		t.Errorf("Mailpit Message-ID %q, sent %q", got.MessageID, id)
	}
	if len(got.To) != 1 || got.To[0].Address != m.To.Address || len(got.Cc)+len(got.Bcc) != 0 {
		t.Errorf("recipients %+v", got)
	}
}
