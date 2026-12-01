package outbox_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/outbox"
)

// NFR-13: a message with attachments is multipart/mixed: the text and
// HTML alternatives first, then each file, base64 in short lines, with
// its name. Without attachments the message is unchanged.
func TestBuildMIMEAttachments(t *testing.T) {
	date := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	csv := []byte("Name,Email\nElder Able,elder.able@example.org\n" + strings.Repeat("x", 200) + "\n")
	html := []byte("<!doctype html><title>Packet</title><p>ünïcode</p>")
	m := msg
	m.Attachments = []outbox.Attachment{
		{Name: "officers.csv", Type: "text/csv; charset=utf-8", Data: csv},
		{Name: "packet.html", Type: "text/html; charset=utf-8", Data: html},
	}
	raw, err := outbox.BuildMIME(from, replyTo, m, "<abc@example.org>", date)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Errorf("line %d is %d characters", i, len(line))
		}
	}
	pm, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mt, ps, _ := mime.ParseMediaType(pm.Header.Get("Content-Type"))
	if mt != "multipart/mixed" {
		t.Fatalf("content type %q", mt)
	}
	mr := multipart.NewReader(pm.Body, ps["boundary"])
	first, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if ct, _, _ := mime.ParseMediaType(first.Header.Get("Content-Type")); ct != "multipart/alternative" {
		t.Errorf("first part %q", ct)
	}
	files := map[string][]byte{}
	for {
		p, err := mr.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if p.Header.Get("Content-Transfer-Encoding") != "base64" {
			t.Errorf("encoding %q", p.Header.Get("Content-Transfer-Encoding"))
		}
		_, dp, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		b, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, p))
		if err != nil {
			t.Fatal(err)
		}
		files[dp["filename"]] = b
	}
	if !bytes.Equal(files["officers.csv"], csv) || !bytes.Equal(files["packet.html"], html) || len(files) != 2 {
		t.Errorf("attachments didn't round-trip: %v", files)
	}

	// Header injection through a file name or type is refused.
	for _, a := range []outbox.Attachment{
		{Name: "a.csv\r\nBcc: x@example.org", Data: csv},
		{Name: "a.csv", Type: "text/csv\r\nBcc: x@example.org", Data: csv},
		{Name: "../a.csv", Data: csv},
		{Name: "", Data: csv},
	} {
		m.Attachments = []outbox.Attachment{a}
		if _, err := outbox.BuildMIME(from, replyTo, m, "<abc@example.org>", date); err == nil {
			t.Errorf("accepted attachment %q / %q", a.Name, a.Type)
		}
	}

	// No attachments: still multipart/alternative.
	raw, _ = outbox.BuildMIME(from, replyTo, msg, "<abc@example.org>", date)
	parse(t, raw)
}
