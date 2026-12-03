// Package auth signs people in (ACC-4, ACC-6, ACC-9): single-use
// emailed sign-in links, sessions, the authenticator-app step and
// recovery codes for administrators, and the form token that guards
// signed-in pages against cross-site posts.
//
// Every secret it hands out (a link token, a session ID) is random and
// stored only as a SHA-256 hash, so a copy of the database can't be used
// to sign in. Opening a link never signs anyone in: the change happens
// only when the page's form is submitted (ACC-5).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/person"
)

const stamp = "2006-01-02T15:04:05Z" // stored times, UTC

func fmtTime(t time.Time) string { return t.UTC().Format(stamp) }

func parseTime(s string) (time.Time, error) { return time.Parse(stamp, s) }

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier = person.Querier

// secretLen is the length of a link token or session ID: 32 random
// bytes written as 43 URL-safe characters.
const secretLen = 43

func newSecret() string {
	var b [32]byte
	rand.Read(b[:]) // never returns an error (crypto/rand, Go 1.24+)
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// wellFormed rejects anything that can't be a secret before touching
// the database.
func wellFormed(s string) bool {
	if len(s) != secretLen {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil
}

// holder is the column naming a person in the sign-in tables.
func holder(p person.Ref) string {
	if p.Kind == person.Officer {
		return "officer_id"
	}
	return "staff_id"
}

func refOf(officerID, staffID sql.NullInt64) person.Ref {
	if officerID.Valid {
		return person.OfficerRef(officerID.Int64)
	}
	return person.StaffRef(staffID.Int64)
}

// MaySignIn reports whether a person may sign in now: active and
// holding a role that allows it (access.SignIn). The packet mailbox,
// inactive people and staff without a role may not.
func MaySignIn(ctx context.Context, q Querier, p person.Ref) (bool, error) {
	return access.Can(ctx, q, p, access.SignIn)
}

// SafeNext returns next if it is a path on this site, and "" otherwise,
// so a sign-in can never send someone to another site.
func SafeNext(next string) string {
	if len(next) > 512 || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.HasPrefix(next, "/\\") || strings.HasPrefix(next, "/signin") || strings.HasPrefix(next, "/signout") {
		return ""
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ""
		}
	}
	return next
}

var (
	ErrInvalid = errors.New("auth: not recognized")
	ErrExpired = errors.New("auth: expired")
	ErrUsed    = errors.New("auth: already used")
)
