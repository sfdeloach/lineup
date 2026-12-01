package notice

import (
	"bytes"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"net/mail"
	"strings"
	texttemplate "text/template"

	"github.com/sfdeloach/lineup/internal/outbox"
)

// Email templates: for each kind, <kind>.txt defines "subject" and
// "text", and <kind>.html defines "html".
//
//go:embed templates/email/*
var emailFS embed.FS

var (
	emailText = texttemplate.Must(texttemplate.ParseFS(emailFS, "templates/email/*.txt"))
	emailHTML = htmltemplate.Must(htmltemplate.ParseFS(emailFS, "templates/email/*.html"))
)

// RenderEmail renders a notice as an email to its one recipient.
func RenderEmail(n Notice) (outbox.Message, error) {
	m := outbox.Message{To: mail.Address{Name: n.To.Name, Address: n.To.Email}}
	var b bytes.Buffer

	if err := emailText.ExecuteTemplate(&b, n.Kind+".subject", n); err != nil {
		return m, fmt.Errorf("notice %s: subject: %w", n.Kind, err)
	}
	m.Subject = strings.Join(strings.Fields(b.String()), " ")

	b.Reset()
	if err := emailText.ExecuteTemplate(&b, n.Kind+".text", n); err != nil {
		return m, fmt.Errorf("notice %s: text: %w", n.Kind, err)
	}
	m.Text = trimLines(b.String())

	b.Reset()
	if err := emailHTML.ExecuteTemplate(&b, n.Kind+".html", n); err != nil {
		return m, fmt.Errorf("notice %s: html: %w", n.Kind, err)
	}
	m.HTML = b.String()
	m.Attachments = n.Attachments
	return m, nil
}
