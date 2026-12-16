package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
)

// seededDB makes a seeded database and returns its path.
func seededDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	return dbPath
}

// enrolAvery sets up Admin Avery's app, sealed with the key in path.
func enrolAvery(t *testing.T, dbPath, keyPath string) []byte {
	t.Helper()
	ctx := context.Background()
	k, err := keyfile.Read(keyPath, "test")
	if err != nil {
		t.Fatal(err)
	}
	box := totp.NewBox(k)
	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var id int64
	d.QueryRow(`SELECT id FROM staff WHERE name = 'Admin Avery'`).Scan(&id)
	p := person.StaffRef(id)
	now := time.Now()
	secret, err := auth.StartEnrol(ctx, d, box, p, now)
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := d.Begin()
	if _, ok, err := auth.ConfirmEnrol(ctx, tx, box, p, totp.Code(secret, now), now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return secret
}

func sealedWithOther(t *testing.T, dbPath, keyPath string) int {
	t.Helper()
	k, err := keyfile.Read(keyPath, "test")
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.OpenMigrated(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	n, err := auth.SealedWithOther(context.Background(), d, totp.NewBox(k))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// ACC-6: serve won't start without a good TOTP key, and says why without
// quoting the file.
func TestServeRefusesBadTOTPKey(t *testing.T) {
	t.Setenv(envSMTPUser, "")
	t.Setenv(envSMTPPassword, "")
	t.Setenv(envSESTopic, "")
	dir := t.TempDir()
	open := filepath.Join(dir, "open.key")
	keyfile.Generate(open)
	os.Chmod(open, 0o644)
	bad := filepath.Join(dir, "bad.key")
	os.WriteFile(bad, []byte("secret-looking-junk\n"), 0o600)
	for _, c := range []struct{ path, want string }{
		{"", "no key file given (LINEUP_TOTP_KEY_FILE or -totp-key)"},
		{filepath.Join(dir, "missing.key"), "no such file"},
		{open, "chmod 600"},
		{bad, "want 64 hex digits"},
	} {
		t.Setenv(envTOTPKey, c.path)
		var out bytes.Buffer
		code := run(context.Background(), []string{"serve", "-db", filepath.Join(dir, "lineup.db"), "-addr", "127.0.0.1:18093"}, &out, &out)
		o := out.String()
		if code == 0 || !strings.Contains(o, "TOTP key: bad key file") || !strings.Contains(o, c.want) ||
			!strings.Contains(o, "lineup totp keygen") || strings.Contains(o, "junk") {
			t.Errorf("%q: exit %d:\n%s", filepath.Base(c.path), code, o)
		}
	}
}

// NOT-13, NFR-4: SMTP credentials come both or neither, and are never
// echoed.
func TestServeSMTPCredentialsPair(t *testing.T) {
	withTOTPKey(t)
	t.Setenv(envSESTopic, "")
	for _, c := range [][2]string{{"AKIAEXAMPLEUSER", ""}, {"", "example-password-value"}} {
		t.Setenv(envSMTPUser, c[0])
		t.Setenv(envSMTPPassword, c[1])
		var out bytes.Buffer
		code := run(context.Background(), []string{"serve", "-db", filepath.Join(t.TempDir(), "lineup.db")}, &out, &out)
		o := out.String()
		if code == 0 || !strings.Contains(o, "set both LINEUP_SMTP_USER and LINEUP_SMTP_PASSWORD, or neither") ||
			strings.Contains(o, "EXAMPLE") || strings.Contains(o, "example-password") {
			t.Errorf("%v: exit %d:\n%s", c, code, o)
		}
	}
}

// ACC-6, NOT-13: with credentials serve logs that SMTP auth is on (never
// the user or password), and an app sealed with another key is logged
// as an error without stopping serve.
func TestServeLogsSMTPAuthAndOtherKey(t *testing.T) {
	t.Setenv(envHeartbeat, "")
	t.Setenv(envSESTopic, "")
	t.Setenv(envSMTPUser, "AKIAEXAMPLEUSER")
	t.Setenv(envSMTPPassword, "example-password-value")
	dbPath := seededDB(t)
	oldKey := filepath.Join(t.TempDir(), "old.key")
	keyfile.Generate(oldKey)
	enrolAvery(t, dbPath, oldKey)
	withTOTPKey(t) // a different key

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	out := &syncBuffer{}
	go func() {
		done <- run(ctx, []string{"serve", "-db", dbPath, "-addr", "127.0.0.1:18092", "-smtp", "127.0.0.1:1"}, out, out)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://127.0.0.1:18092/guide/L1")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("serve did not start: %v\n%s", err, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("serve exit %d:\n%s", code, out.String())
	}
	log := out.String()
	for _, want := range []string{"smtp auth on (STARTTLS required)",
		"level=ERROR msg=\"1 authenticator apps were sealed with another TOTP key"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "EXAMPLE") || strings.Contains(log, "example-password") || strings.Contains(log, ".key") {
		t.Errorf("log shows a credential or key path:\n%s", log)
	}
}

// ACC-6: lineup totp keygen makes a key once; rekey moves every app to
// a new key, or changes nothing.
func TestCLITOTPKeygenRekey(t *testing.T) {
	dbPath := seededDB(t)
	dir := t.TempDir()
	oldKey, newKey, stray := filepath.Join(dir, "old.key"), filepath.Join(dir, "new.key"), filepath.Join(dir, "stray.key")
	t.Setenv(envTOTPKey, "")

	if code, out := cli(t, "totp", "keygen"); code == 0 || !strings.Contains(out, "-totp-key or LINEUP_TOTP_KEY_FILE") {
		t.Errorf("keygen with no path: %d %s", code, out)
	}
	for _, p := range []string{oldKey, newKey, stray} {
		if code, out := cli(t, "totp", "keygen", "-totp-key", p); code != 0 || !strings.Contains(out, "Made a new TOTP key") {
			t.Fatalf("keygen: %d %s", code, out)
		}
	}
	if st, _ := os.Stat(oldKey); st.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", st.Mode())
	}
	before, _ := os.ReadFile(oldKey)
	if code, _ := cli(t, "totp", "keygen", "-totp-key", oldKey); code == 0 {
		t.Error("keygen overwrote a key")
	}
	if after, _ := os.ReadFile(oldKey); !bytes.Equal(before, after) {
		t.Error("the key changed")
	}

	enrolAvery(t, dbPath, oldKey)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"totp", "rekey", "-db", dbPath, "-totp-key", oldKey}, "give the new key file: -new-key NEW"},
		{[]string{"totp", "rekey", "-db", dbPath, "-totp-key", oldKey, "-new-key", oldKey}, "the same as the current one"},
		{[]string{"totp", "rekey", "-db", dbPath, "-totp-key", stray, "-new-key", newKey}, "nothing was changed"},
		{[]string{"totp", "rekey", "-db", dbPath, "-totp-key", oldKey, "-new-key", filepath.Join(dir, "none.key")}, "new TOTP key: bad key file"},
	} {
		if code, out := cli(t, c.args...); code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("%v: %d %s", c.args[1:], code, out)
		}
	}
	if n := sealedWithOther(t, dbPath, oldKey); n != 0 {
		t.Fatalf("a refused rekey moved %d apps", n)
	}

	code, out := cli(t, "totp", "rekey", "-db", dbPath, "-totp-key", oldKey, "-new-key", newKey)
	if code != 0 || !strings.Contains(out, "Sealed 1 authenticator apps with the new key") ||
		!strings.Contains(out, "LINEUP_TOTP_KEY_FILE") {
		t.Fatalf("rekey: %d %s", code, out)
	}
	if n := sealedWithOther(t, dbPath, newKey); n != 0 {
		t.Errorf("%d apps not on the new key", n)
	}

	// The old form of reset still works.
	if code, out := cli(t, "totp", "-db", dbPath, "reset", "admin.avery@example.org"); code != 0 {
		t.Errorf("reset: %d %s", code, out)
	}
	if code, out := cli(t, "totp", "-db", dbPath, "frobnicate"); code == 0 || !strings.Contains(out, "keygen, or rekey") {
		t.Errorf("unknown: %d %s", code, out)
	}
}
