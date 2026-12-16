// Package backup makes and restores Lineup's encrypted nightly backups
// (NFR-3): a SQLite snapshot (VACUUM INTO), checked, then encrypted with
// AES-256-GCM and a 32-byte key kept in a file, all with the standard
// library. Backups and their local copies are kept records_days at most,
// so the deletions in REC-2 and REC-3 take effect in them too.
//
// The key is symmetric: whoever holds the key file can read every
// backup. It lives on the server beside the database it protects, and a
// copy is kept in the break-glass envelope (NFR-5); without it no backup
// can be restored.
package backup

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/sfdeloach/lineup/internal/keyfile"
)

// The file format:
//
//	header: magic (10 bytes) | nonce prefix (7 random bytes)
//	then chunks of up to ChunkSize plaintext bytes, each sealed with
//	AES-256-GCM (16-byte tag), nonce = prefix | 4-byte big-endian chunk
//	counter | 1 if the last chunk else 0, and the header as additional
//	data.
//
// This is the STREAM construction: a chunk can't be dropped, reordered,
// moved to another file or cut off without decryption failing. Every
// file, even an empty one, ends with a last chunk.
const (
	magic     = "LINEUPBK1\n"
	prefixLen = 7
	headerLen = len(magic) + prefixLen
	// ChunkSize is how much plaintext each sealed chunk holds.
	ChunkSize = 64 << 10
	tagLen    = 16
)

// KeyLen is the key's length in bytes: AES-256.
const KeyLen = keyfile.Len

// Key is a backup key.
type Key = keyfile.Key

var (
	// ErrBadFile means the data isn't a backup, was changed, was cut
	// short, or was made with another key.
	ErrBadFile = errors.New("backup: not a Lineup backup, damaged, or made with another key")
	// ErrKeyFile means the key file is missing, malformed or readable
	// by others.
	ErrKeyFile = keyfile.ErrBad
)

// Keygen writes a new random key to path, readable by its owner only.
// It never replaces an existing file.
func Keygen(path string) error { return keyfile.Generate(path) }

// ReadKey reads a key file written by Keygen: 64 hex digits. It refuses
// a file that its group or others can read.
func ReadKey(path string) (Key, error) {
	k, err := keyfile.Read(path, "LINEUP_BACKUP_KEY_FILE or -key")
	if err != nil {
		return k, fmt.Errorf("backup: %w", err)
	}
	return k, nil
}

func aead(k Key) (cipher.AEAD, error) {
	b, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func nonce(prefix []byte, counter uint32, last bool) []byte {
	n := make([]byte, 12)
	copy(n, prefix)
	binary.BigEndian.PutUint32(n[prefixLen:], counter)
	if last {
		n[11] = 1
	}
	return n
}

// Encrypt reads all of r and writes it to w, encrypted with k.
func Encrypt(w io.Writer, r io.Reader, k Key) error {
	g, err := aead(k)
	if err != nil {
		return err
	}
	header := make([]byte, headerLen)
	copy(header, magic)
	if _, err := rand.Read(header[len(magic):]); err != nil {
		return err
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	prefix := header[len(magic):]
	br := bufio.NewReaderSize(r, ChunkSize)
	buf := make([]byte, ChunkSize)
	out := make([]byte, 0, ChunkSize+tagLen)
	for counter := uint32(0); ; counter++ {
		n, err := io.ReadFull(br, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return err
		}
		last := err != nil
		if !last {
			// A full chunk: it is the last if nothing follows.
			if _, perr := br.Peek(1); perr == io.EOF {
				last = true
			} else if perr != nil {
				return perr
			}
		}
		if counter == ^uint32(0) && !last {
			return errors.New("backup: too large")
		}
		out = g.Seal(out[:0], nonce(prefix, counter, last), buf[:n], header)
		if _, err := w.Write(out); err != nil {
			return err
		}
		if last {
			return nil
		}
	}
}

// Decrypt reads a backup from r and writes its plaintext to w. It
// returns ErrBadFile if the data was changed, cut short or made with
// another key; w may then hold part of the plaintext, so write to a
// temporary file and keep it only on success.
func Decrypt(w io.Writer, r io.Reader, k Key) error {
	g, err := aead(k)
	if err != nil {
		return err
	}
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(r, header); err != nil || !bytes.Equal(header[:len(magic)], []byte(magic)) {
		return ErrBadFile
	}
	prefix := header[len(magic):]
	br := bufio.NewReaderSize(r, ChunkSize+tagLen)
	buf := make([]byte, ChunkSize+tagLen)
	out := make([]byte, 0, ChunkSize)
	for counter := uint32(0); ; counter++ {
		n, err := io.ReadFull(br, buf)
		if err == io.EOF {
			return ErrBadFile // cut off: no last chunk
		}
		if err != nil && err != io.ErrUnexpectedEOF {
			return err
		}
		last := err == io.ErrUnexpectedEOF
		if !last {
			if _, perr := br.Peek(1); perr == io.EOF {
				last = true
			} else if perr != nil {
				return perr
			}
		}
		out, err = g.Open(out[:0], nonce(prefix, counter, last), buf[:n], header)
		if err != nil {
			return ErrBadFile
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
		if last {
			return nil
		}
		if counter == ^uint32(0) {
			return ErrBadFile
		}
	}
}
