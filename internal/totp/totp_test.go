package totp

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B, SHA-1, with its 8-digit values.
func TestRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		unix int64
		want string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	} {
		at := time.Unix(c.unix, 0)
		if got := hotp(secret, uint64(Step(at)), 8); got != c.want {
			t.Errorf("T=%d: got %s, want %s", c.unix, got, c.want)
		}
		if got := Code(secret, at); got != c.want[2:] {
			t.Errorf("T=%d: 6-digit code %s, want %s", c.unix, got, c.want[2:])
		}
	}
}

func TestVerify(t *testing.T) {
	secret := NewSecret()
	if len(secret) != SecretSize {
		t.Fatalf("secret is %d bytes", len(secret))
	}
	now := time.Date(2026, 12, 2, 10, 0, 15, 0, time.UTC)
	step := Step(now)

	// The current step, and one either side, are accepted.
	for _, d := range []time.Duration{-Period, 0, Period} {
		code := Code(secret, now.Add(d))
		got, ok := Verify(secret, code, now, 0)
		if !ok || got != Step(now.Add(d)) {
			t.Errorf("offset %v: got step %d, %v", d, got, ok)
		}
	}
	// Two steps away is refused.
	for _, d := range []time.Duration{-2 * Period, 2 * Period} {
		if _, ok := Verify(secret, Code(secret, now.Add(d)), now, 0); ok {
			t.Errorf("offset %v accepted", d)
		}
	}
	// Spaces and dashes are ignored.
	c := Code(secret, now)
	if _, ok := Verify(secret, c[:3]+" "+c[3:], now, 0); !ok {
		t.Error("code with a space refused")
	}
	// A code used once is refused again (replay), and so is an earlier one.
	if _, ok := Verify(secret, c, now, step); ok {
		t.Error("replayed code accepted")
	}
	if _, ok := Verify(secret, Code(secret, now.Add(-Period)), now, step); ok {
		t.Error("earlier code accepted after a later one was used")
	}
	// Junk.
	for _, bad := range []string{"", "12345", "1234567", "abcdef", "12345x"} {
		if _, ok := Verify(secret, bad, now, 0); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	// Another secret's code.
	if _, ok := Verify(NewSecret(), c, now, 0); ok {
		t.Error("another secret's code accepted (a 1 in 333,333 chance)")
	}
}

func TestEncodings(t *testing.T) {
	secret := bytes.Repeat([]byte{0xff}, SecretSize)
	if got := Encode(secret); len(got) != 32 || strings.Contains(got, "=") {
		t.Errorf("Encode = %q", got)
	}
	g := Grouped(secret)
	if len(strings.Fields(g)) != 8 || strings.ReplaceAll(g, " ", "") != Encode(secret) {
		t.Errorf("Grouped = %q", g)
	}
	u := URI(secret, "Lineup", "Admin Avery")
	for _, want := range []string{"otpauth://totp/Lineup:Admin%20Avery?", "secret=" + Encode(secret), "issuer=Lineup", "digits=6", "period=30", "algorithm=SHA1"} {
		if !strings.Contains(u, want) {
			t.Errorf("URI %q lacks %q", u, want)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes := NewRecoveryCodes()
	if len(codes) != RecoveryCount {
		t.Fatalf("%d codes", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) != 11 || c[5] != '-' {
			t.Errorf("code %q not xxxxx-xxxxx", c)
		}
		for _, r := range strings.ReplaceAll(c, "-", "") {
			if strings.ContainsRune("01ilo", r) {
				t.Errorf("code %q has a look-alike %q", c, r)
			}
		}
		if seen[c] {
			t.Errorf("duplicate %q", c)
		}
		seen[c] = true
		h := HashRecovery(c)
		if len(h) != 32 {
			t.Fatalf("hash %x", h)
		}
		// Typed without the dash, in capitals, with spaces: same hash.
		typed := strings.ToUpper(c[:5] + " " + c[6:])
		if !bytes.Equal(HashRecovery(typed), h) {
			t.Errorf("%q and %q hash differently", c, typed)
		}
	}
	for _, bad := range []string{"", "abcde", "abcde-fghij-k", "0bcde-fghij", "abcde_fghij"} {
		if HashRecovery(bad) != nil {
			t.Errorf("%q hashed", bad)
		}
	}
}
