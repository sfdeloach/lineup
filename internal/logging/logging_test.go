package logging_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/logging"
)

func TestScrub(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		// Addresses (ACC-7).
		{"550 5.1.1 <able@example.org>: Recipient address rejected", "550 5.1.1 <[email]>: Recipient address rejected"},
		{"to elder.able+x@example.org failed", "to [email] failed"},
		{"Elder Able <able@example.org>", "Elder Able <[email]>"},
		{"user@localhost", "[email]"},
		// Numbers.
		{"mobile +14075550100", "mobile [phone]"},
		{"call (407) 555-0100 now", "call [phone] now"},
		{"407-555-0100", "[phone]"},
		{"407.555.0100", "[phone]"},
		{"4075550100", "[phone]"},
		// Tokens in paths.
		{"/a/AbCdEfGhIjKlMnOpQrStUv", "/a/[token]"},
		{"/a/AbCdEfGhIjKlMnOpQrStUv/standby", "/a/[token]/standby"},
		{"GET /signin/x_Y-z0123456789abcdefgh failed", "GET /signin/[token] failed"},
		// Left alone.
		{"job publish:svc:12 done", "job publish:svc:12 done"},
		{"id=4031 attempts=3", "id=4031 attempts=3"},
		{"2026-12-08T15:04:05Z", "2026-12-08T15:04:05Z"},
		{"2026-12-08 15:04:05.123 -0500 EST", "2026-12-08 15:04:05.123 -0500 EST"},
		{"lineup-20261208T150405Z.db.enc", "lineup-20261208T150405Z.db.enc"},
		{"455123 bytes", "455123 bytes"},
		{"late=1h10m0s", "late=1h10m0s"},
		{"who=staff:1", "who=staff:1"},
		{"sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},
		{"route=GET /admin/officers/{id}", "route=GET /admin/officers/{id}"},
		{"/admin/print/2027-01-03", "/admin/print/2027-01-03"},
	} {
		if got := logging.Scrub(c.in); got != c.want {
			t.Errorf("Scrub(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

type ref string

func (r ref) String() string { return string(r) }

func TestLoggerScrubsEverything(t *testing.T) {
	var buf bytes.Buffer
	log := logging.New(&buf)
	log.Error("send to able@example.org failed",
		"err", fmt.Errorf("smtp: %w", errors.New("550 <able@example.org> rejected")),
		"path", "/a/AbCdEfGhIjKlMnOpQrStUv",
		"who", ref("mobile +14075550100"),
		"any", []string{"baker@example.org"},
		"id", 42,
		"late", 70*time.Minute,
	)
	log.WithGroup("g").Info("x", "s", "(407) 555-0100")
	out := buf.String()
	for _, bad := range []string{"@", "AbCdEfGh", "4075550100", "555-0100"} {
		if strings.Contains(out, bad) {
			t.Errorf("log holds %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{"[email]", "/a/[token]", "[phone]", "id=42", "late=1h10m0s"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}
