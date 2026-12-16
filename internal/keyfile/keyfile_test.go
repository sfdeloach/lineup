package keyfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/keyfile"
)

// NFR-3, ACC-6, NFR-14: a key file is made once, readable by its owner
// only, and refused if others can read it or it is malformed.
func TestGenerateRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.key")
	if err := keyfile.Generate(path); err != nil {
		t.Fatal(err)
	}
	if err := keyfile.Generate(path); err == nil {
		t.Error("Generate replaced an existing key")
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", st.Mode(), err)
	}
	k, err := keyfile.Read(path, "X")
	if err != nil || k == (keyfile.Key{}) {
		t.Fatalf("Read = %v", err)
	}
	other := filepath.Join(dir, "b.key")
	keyfile.Generate(other)
	k2, _ := keyfile.Read(other, "X")
	if k.ID() == k2.ID() || k.ID() != k.ID() {
		t.Error("key IDs should differ between keys and be stable for one")
	}

	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		os.Chmod(path, mode)
		if _, err := keyfile.Read(path, "X"); !errors.Is(err, keyfile.ErrBad) || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %v: err = %v", mode, err)
		}
	}
	os.Chmod(path, 0o400) // read-only for the owner is fine (a systemd credential)
	if _, err := keyfile.Read(path, "X"); err != nil {
		t.Errorf("mode 0400: %v", err)
	}

	short := filepath.Join(dir, "short.key")
	os.WriteFile(short, []byte(strings.Repeat("ab", keyfile.Len-1)+"\n"), 0o600)
	bad := filepath.Join(dir, "bad.key")
	os.WriteFile(bad, []byte("not hex\n"), 0o600)
	for _, p := range []string{short, bad, filepath.Join(dir, "missing.key")} {
		if _, err := keyfile.Read(p, "X"); !errors.Is(err, keyfile.ErrBad) {
			t.Errorf("Read(%s): err = %v", filepath.Base(p), err)
		}
	}
	if _, err := keyfile.Read("", "LINEUP_X or -x"); !errors.Is(err, keyfile.ErrBad) || !strings.Contains(err.Error(), "LINEUP_X or -x") {
		t.Errorf("empty path: err = %v", err)
	}
}

// The messages never quote the file's contents.
func TestReadNeverQuotesContents(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k")
	secret := strings.Repeat("zz", keyfile.Len)
	os.WriteFile(p, []byte(secret), 0o600)
	_, err := keyfile.Read(p, "X")
	if err == nil || strings.Contains(err.Error(), "zz") {
		t.Errorf("err = %v", err)
	}
}
