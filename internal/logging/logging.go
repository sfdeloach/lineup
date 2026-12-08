// Package logging makes Lineup's logger. Logs are for running the
// system, not a record of people: they name people only by reference
// (staff:1, officer:3), never by name, address or number, and journald
// keeps them 30 days or less (REC-2, REC-3, ACC-7).
//
// Call sites already log only references, ids, kinds and counts. The
// handler is the safety net behind them: every message, string and
// error passes through Scrub, so an address quoted in a mail server's
// error or a token in a path never reaches the log.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"regexp"
)

// New returns a text logger writing to w (journald, under systemd) that
// scrubs every message, string, error and Stringer it logs.
func New(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{ReplaceAttr: replace}))
}

func replace(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(Scrub(a.Value.String()))
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case error:
			a.Value = slog.StringValue(Scrub(v.Error()))
		case fmt.Stringer:
			a.Value = slog.StringValue(Scrub(v.String()))
		default:
			a.Value = slog.StringValue(Scrub(fmt.Sprint(v)))
		}
	}
	return a
}

var (
	// Anything with an @ in the middle: user@host, <user@host>.
	email = regexp.MustCompile(`[^\s<>"'(),;:\[\]]+@[^\s<>"'(),;:\[\]]+`)
	// Single-use links: /a/<token>, /signin/<token>.
	token = regexp.MustCompile(`(/(?:a|signin)/)[A-Za-z0-9_-]{8,}`)
	// E.164 (+14075550100), and 10 to 15 digits on their own.
	phoneDigits = regexp.MustCompile(`\+\d{7,15}\b|\b\d{10,15}\b`)
	// US-style: (407) 555-0100, 407-555-0100, 407.555.0100.
	phoneUS = regexp.MustCompile(`(?:\(\d{3}\)|\b\d{3})[ .-]?\d{3}[ .-]\d{4}\b`)
)

// Scrub replaces email addresses, phone numbers and link tokens in s.
// Ids, dates, times and durations are left alone.
func Scrub(s string) string {
	s = email.ReplaceAllString(s, "[email]")
	s = token.ReplaceAllString(s, "${1}[token]")
	s = phoneDigits.ReplaceAllString(s, "[phone]")
	return phoneUS.ReplaceAllString(s, "[phone]")
}
