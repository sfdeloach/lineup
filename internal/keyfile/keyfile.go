// Package keyfile reads and writes the 32-byte keys Lineup keeps in
// files on the server: the backup key (NFR-3) and the key that seals
// administrators' authenticator secrets (ACC-6). A key file holds 64 hex
// digits and must be readable by its owner only; a new one is never
// written over an existing file.
package keyfile

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Len is a key's length in bytes: AES-256.
const Len = 32

// Key is a key read from a key file.
type Key [Len]byte

// IDLen is the length of a key's ID.
const IDLen = 8

// ID names a key without revealing it: the first 8 bytes of a SHA-256
// hash of it. It lets data sealed with a key say which key that was.
func (k Key) ID() [IDLen]byte {
	h := sha256.New()
	h.Write([]byte("lineup key id\x00"))
	h.Write(k[:])
	var id [IDLen]byte
	copy(id[:], h.Sum(nil))
	return id
}

// ErrBad means the key file is missing, malformed or readable by
// others. Its messages never include the file's contents.
var ErrBad = errors.New("bad key file")

// Generate writes a new random key to path, readable by its owner only.
// It never replaces an existing file.
func Generate(path string) error {
	var k Key
	rand.Read(k[:]) // never returns an error (crypto/rand, Go 1.24+)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, hex.EncodeToString(k[:])); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read reads a key file written by Generate. It refuses a file that its
// group or others can read. how tells the person how to give the file,
// such as "LINEUP_BACKUP_KEY_FILE or -key", for the message when path is
// empty.
func Read(path, how string) (Key, error) {
	var k Key
	if path == "" {
		return k, fmt.Errorf("%w: no key file given (%s)", ErrBad, how)
	}
	st, err := os.Stat(path)
	if err != nil {
		return k, fmt.Errorf("%w: %v", ErrBad, errors.Unwrap(err))
	}
	if st.Mode().Perm()&0o077 != 0 {
		return k, fmt.Errorf("%w: it must be readable by its owner only (chmod 600)", ErrBad)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return k, fmt.Errorf("%w: %v", ErrBad, errors.Unwrap(err))
	}
	raw, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != Len {
		return k, fmt.Errorf("%w: want %d hex digits", ErrBad, 2*Len)
	}
	copy(k[:], raw)
	return k, nil
}
