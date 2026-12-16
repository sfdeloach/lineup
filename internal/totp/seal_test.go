package totp_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/totp"
)

func newKey() keyfile.Key {
	var k keyfile.Key
	rand.Read(k[:])
	return k
}

// ACC-6, NFR-4: a secret is sealed for one person with one key, and
// anything else is refused.
func TestBox(t *testing.T) {
	box := totp.NewBox(newKey())
	secret := totp.NewSecret()
	sealed := box.Seal("officer:3", secret)
	if len(sealed) != totp.SealedSize || totp.SealedSize != 57 {
		t.Fatalf("sealed size = %d (SealedSize %d), want 57", len(sealed), totp.SealedSize)
	}
	if bytes.Contains(sealed, secret) || bytes.Contains(sealed, secret[:8]) {
		t.Error("the sealed secret holds the secret in the clear")
	}
	got, err := box.Open("officer:3", sealed)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("Open = %x, %v", got, err)
	}
	if again := box.Seal("officer:3", secret); bytes.Equal(again, sealed) {
		t.Error("two seals of one secret are equal: the nonce isn't random")
	}
	if !box.SealedWith(sealed) {
		t.Error("SealedWith = false for its own key")
	}

	other := totp.NewBox(newKey())
	if _, err := other.Open("officer:3", sealed); !errors.Is(err, totp.ErrOtherKey) {
		t.Errorf("another key: err = %v, want ErrOtherKey", err)
	}
	if other.SealedWith(sealed) {
		t.Error("SealedWith = true for another key")
	}

	for name, s := range map[string][]byte{
		"other person": nil, // set below
		"short":        sealed[:len(sealed)-1],
		"long":         append(append([]byte{}, sealed...), 0),
		"empty":        nil,
		"raw secret":   secret,
	} {
		holder := "officer:3"
		if name == "other person" {
			s, holder = sealed, "staff:3"
		}
		if _, err := box.Open(holder, s); !errors.Is(err, totp.ErrSealed) {
			t.Errorf("%s: err = %v, want ErrSealed", name, err)
		}
	}
	for i := range sealed {
		if i >= 1 && i < 9 {
			continue // the key ID: ErrOtherKey, checked above
		}
		bad := append([]byte{}, sealed...)
		bad[i] ^= 1
		if _, err := box.Open("officer:3", bad); !errors.Is(err, totp.ErrSealed) {
			t.Errorf("byte %d flipped: err = %v, want ErrSealed", i, err)
		}
	}
}
