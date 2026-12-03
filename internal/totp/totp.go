// Package totp checks administrators' authenticator-app codes and
// recovery codes (ACC-6), using only the standard library.
//
// Codes follow RFC 6238 with the settings every authenticator app
// assumes: HMAC-SHA1, 6 digits, a 30-second step. A code is accepted
// for the step before and after the current one, to allow for a phone's
// clock being a little off, and never for a step at or before the last
// one used, so a code seen over someone's shoulder can't be used again.
//
// Recovery codes are ten characters from an alphabet without look-alike
// characters, written xxxxx-xxxxx, and stored only as SHA-256 hashes.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Period is the length of one step.
	Period = 30 * time.Second
	// Digits is the length of a code.
	Digits = 6
	// SecretSize is the length of a secret in bytes (160 bits, as RFC 4226
	// recommends for HMAC-SHA1).
	SecretSize = 20
	// Skew is how many steps either side of now are accepted.
	Skew = 1
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a new random secret.
func NewSecret() []byte {
	b := make([]byte, SecretSize)
	rand.Read(b) // never returns an error (crypto/rand, Go 1.24+)
	return b
}

// Encode writes a secret in base32, as authenticator apps expect it.
func Encode(secret []byte) string { return b32.EncodeToString(secret) }

// Grouped writes a secret in base32 in groups of four, to be typed into
// an authenticator app by hand. Apps ignore the spaces.
func Grouped(secret []byte) string {
	s := Encode(secret)
	var parts []string
	for len(s) > 4 {
		parts = append(parts, s[:4])
		s = s[4:]
	}
	return strings.Join(append(parts, s), " ")
}

// URI is the otpauth:// link that adds the secret to an authenticator
// app when tapped on a phone. account names the account in the app.
func URI(secret []byte, issuer, account string) string {
	v := url.Values{}
	v.Set("secret", Encode(secret))
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", fmt.Sprint(Digits))
	v.Set("period", fmt.Sprint(int(Period/time.Second)))
	label := url.PathEscape(issuer + ":" + account)
	return "otpauth://totp/" + label + "?" + v.Encode()
}

// Step is the step a time falls in.
func Step(t time.Time) int64 { return t.Unix() / int64(Period/time.Second) }

// hotp is RFC 4226's HOTP value for a counter, with n digits.
func hotp(secret []byte, counter uint64, n int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range n {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", n, v%mod)
}

// Code returns the code for a time.
func Code(secret []byte, t time.Time) string {
	return hotp(secret, uint64(Step(t)), Digits)
}

// Clean strips the spaces and dashes a person may type in a code.
func Clean(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, code)
}

// Verify reports whether code is right for time t, and the step it
// matched. A step at or before lastStep is refused, so each code works
// once. Pass the matched step as lastStep next time.
func Verify(secret []byte, code string, t time.Time, lastStep int64) (int64, bool) {
	code = Clean(code)
	if len(code) != Digits {
		return 0, false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	now := Step(t)
	for s := now - Skew; s <= now+Skew; s++ {
		if s <= lastStep || s < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(secret, uint64(s), Digits)), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

// RecoveryCount is how many recovery codes a set has.
const RecoveryCount = 10

// recoveryAlphabet leaves out 0, 1, i, l and o, which are easily
// misread on paper.
const recoveryAlphabet = "23456789abcdefghjkmnpqrstuvwxyz"

const recoveryLen = 10

// NewRecoveryCodes returns a new set of recovery codes, written
// xxxxx-xxxxx.
func NewRecoveryCodes() []string {
	codes := make([]string, RecoveryCount)
	for i := range codes {
		var b strings.Builder
		for j := range recoveryLen {
			if j == recoveryLen/2 {
				b.WriteByte('-')
			}
			b.WriteByte(recoveryAlphabet[randIndex(len(recoveryAlphabet))])
		}
		codes[i] = b.String()
	}
	return codes
}

// randIndex returns a uniform random index below n (n < 256), by
// rejecting bytes that would bias the result.
func randIndex(n int) int {
	limit := 256 - 256%n
	var b [1]byte
	for {
		rand.Read(b[:])
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// NormalizeRecovery returns a typed recovery code in its stored form
// (lower case, no dash or spaces), and whether it can be a recovery code
// at all.
func NormalizeRecovery(code string) (string, bool) {
	code = strings.ToLower(Clean(code))
	if len(code) != recoveryLen {
		return "", false
	}
	for _, c := range code {
		if !strings.ContainsRune(recoveryAlphabet, c) {
			return "", false
		}
	}
	return code, true
}

// HashRecovery is the stored hash of a recovery code, typed in any form
// NormalizeRecovery accepts. It returns nil for something that can't be
// a recovery code.
func HashRecovery(code string) []byte {
	n, ok := NormalizeRecovery(code)
	if !ok {
		return nil
	}
	h := sha256.Sum256([]byte(n))
	return h[:]
}
