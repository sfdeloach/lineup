package totp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"

	"github.com/sfdeloach/lineup/internal/keyfile"
)

// Authenticator secrets are sealed before they are stored (ACC-6,
// NFR-4), with AES-256-GCM and a key file of their own, kept apart from
// the backup key. A copy of the database, or a backup and its key, is
// then not enough to make someone's codes.
//
// A sealed secret is SealedSize bytes:
//
//	version (1) | key ID (8) | nonce (12, random) | secret and GCM tag (20 + 16)
//
// The holder (such as "officer:3") is the additional data, so a sealed
// secret copied to another person's row doesn't open. The key ID says
// which key sealed it, so a wrong key gives a clear error rather than
// a code that never matches.
const (
	sealVersion = 1
	nonceLen    = 12
	tagLen      = 16
	// SealedSize is the length of a sealed secret.
	SealedSize = 1 + keyfile.IDLen + nonceLen + SecretSize + tagLen
)

var (
	// ErrOtherKey means the secret was sealed with another key.
	ErrOtherKey = errors.New("totp: secret sealed with another key")
	// ErrSealed means the sealed secret is damaged, belongs to someone
	// else, or isn't a sealed secret at all.
	ErrSealed = errors.New("totp: sealed secret damaged or not this person's")
)

// Box seals and opens authenticator secrets with one key.
type Box struct {
	id   [keyfile.IDLen]byte
	aead cipher.AEAD
}

// NewBox returns a Box for key k.
func NewBox(k keyfile.Key) *Box {
	b, err := aes.NewCipher(k[:])
	if err != nil {
		panic(err) // a 32-byte key never fails
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		panic(err)
	}
	return &Box{id: k.ID(), aead: g}
}

func aad(holder string) []byte { return []byte("lineup-totp-v1|" + holder) }

// Seal seals a secret for its holder.
func (b *Box) Seal(holder string, secret []byte) []byte {
	if len(secret) != SecretSize {
		panic("totp: secret of the wrong size")
	}
	out := make([]byte, 1+keyfile.IDLen+nonceLen, SealedSize)
	out[0] = sealVersion
	copy(out[1:], b.id[:])
	nonce := out[1+keyfile.IDLen:]
	rand.Read(nonce) // never returns an error (crypto/rand, Go 1.24+)
	return b.aead.Seal(out, nonce, secret, aad(holder))
}

// SealedWith reports whether a sealed secret names this Box's key.
func (b *Box) SealedWith(sealed []byte) bool {
	return len(sealed) == SealedSize && bytes.Equal(sealed[1:1+keyfile.IDLen], b.id[:])
}

// Open returns the secret sealed for holder.
func (b *Box) Open(holder string, sealed []byte) ([]byte, error) {
	if len(sealed) != SealedSize || sealed[0] != sealVersion {
		return nil, ErrSealed
	}
	if !b.SealedWith(sealed) {
		return nil, ErrOtherKey
	}
	nonce := sealed[1+keyfile.IDLen : 1+keyfile.IDLen+nonceLen]
	secret, err := b.aead.Open(nil, nonce, sealed[1+keyfile.IDLen+nonceLen:], aad(holder))
	if err != nil {
		return nil, ErrSealed
	}
	return secret, nil
}
