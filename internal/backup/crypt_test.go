package backup_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sfdeloach/lineup/internal/backup"
)

func key(t *testing.T) backup.Key {
	t.Helper()
	var k backup.Key
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal(err)
	}
	return k
}

func seal(t *testing.T, plain []byte, k backup.Key) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := backup.Encrypt(&b, bytes.NewReader(plain), k); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func open(ct []byte, k backup.Key) ([]byte, error) {
	var b bytes.Buffer
	err := backup.Decrypt(&b, bytes.NewReader(ct), k)
	return b.Bytes(), err
}

// NFR-3: a backup decrypts to exactly what was encrypted, whatever its
// size, including empty and an exact number of chunks.
func TestRoundTrip(t *testing.T) {
	k := key(t)
	for _, n := range []int{0, 1, backup.ChunkSize - 1, backup.ChunkSize, backup.ChunkSize + 1, 3 * backup.ChunkSize, 3*backup.ChunkSize + 77} {
		plain := make([]byte, n)
		rand.Read(plain)
		ct := seal(t, plain, k)
		if bytes.Contains(ct, plain) && n > 16 {
			t.Errorf("%d bytes: plaintext visible", n)
		}
		got, err := open(ct, k)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d bytes: round trip failed: %v", n, err)
		}
	}
	// The same data encrypts differently each time (random nonce prefix).
	a, b := seal(t, []byte("Elder Able"), k), seal(t, []byte("Elder Able"), k)
	if bytes.Equal(a, b) {
		t.Error("two encryptions are identical")
	}
}

// NFR-3: a backup that was changed, cut short, reordered, or made with
// another key is refused, never restored wrong.
func TestTamper(t *testing.T) {
	k := key(t)
	plain := make([]byte, 3*backup.ChunkSize+10)
	rand.Read(plain)
	ct := seal(t, plain, k)
	chunk := backup.ChunkSize + 16
	hdr := 17

	cases := map[string][]byte{
		"wrong key":     nil,
		"flipped byte":  append([]byte{}, ct...),
		"flipped magic": append([]byte{}, ct...),
		"cut at chunk":  ct[:hdr+chunk],
		"cut mid-chunk": ct[:hdr+chunk+100],
		"header only":   ct[:hdr],
		"empty":         {},
		"extra bytes":   append(append([]byte{}, ct...), 0),
	}
	cases["flipped byte"][hdr+chunk+5] ^= 1
	cases["flipped magic"][0] ^= 1
	swapped := append([]byte{}, ct...)
	copy(swapped[hdr:hdr+chunk], ct[hdr+chunk:hdr+2*chunk])
	copy(swapped[hdr+chunk:hdr+2*chunk], ct[hdr:hdr+chunk])
	cases["chunks swapped"] = swapped
	// The last chunk dropped: the one before isn't marked last.
	cases["last chunk dropped"] = ct[:hdr+3*chunk]

	for name, c := range cases {
		kk := k
		if name == "wrong key" {
			c, kk = ct, key(t)
		}
		if _, err := open(c, kk); !errors.Is(err, backup.ErrBadFile) {
			t.Errorf("%s: err = %v, want ErrBadFile", name, err)
		}
	}
}

// NFR-3, NFR-14: a key file is made once, readable by its owner only,
// and refused if others can read it.
func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.key")
	if err := backup.Keygen(path); err != nil {
		t.Fatal(err)
	}
	if err := backup.Keygen(path); err == nil {
		t.Error("Keygen replaced an existing key")
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v, %v", st.Mode(), err)
	}
	k, err := backup.ReadKey(path)
	if err != nil || k == (backup.Key{}) {
		t.Fatalf("ReadKey = %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.ReadKey(path); !errors.Is(err, backup.ErrKeyFile) {
		t.Errorf("world-readable key: err = %v", err)
	}
	bad := filepath.Join(dir, "bad.key")
	os.WriteFile(bad, []byte("not hex\n"), 0o600)
	for _, p := range []string{bad, filepath.Join(dir, "missing.key"), ""} {
		if _, err := backup.ReadKey(p); !errors.Is(err, backup.ErrKeyFile) {
			t.Errorf("ReadKey(%q): err = %v", p, err)
		}
	}
}
