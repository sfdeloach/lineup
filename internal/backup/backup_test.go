package backup_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/backup"
	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
)

// dump returns every row of every table, as text, by table.
func dump(t *testing.T, d *sql.DB) map[string][]string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	out := map[string][]string{}
	for _, tb := range tables {
		rs, err := d.Query(`SELECT * FROM ` + tb + ` ORDER BY rowid`)
		if err != nil {
			// WITHOUT ROWID tables have none.
			rs, err = d.Query(`SELECT * FROM ` + tb)
			if err != nil {
				t.Fatal(err)
			}
		}
		cols, _ := rs.Columns()
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out[tb] = append(out[tb], fmt.Sprintf("%v", vals))
		}
		rs.Close()
	}
	return out
}

// NFR-3: a backup restored into a new database holds exactly what the
// live one held, every table and row; the backup file is encrypted and
// only its owner can read it, and no plaintext copy is left behind.
func TestBackupRestore(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	if _, err := lineup.GenerateMorning(ctx, d, date, []string{"09:30", "11:00"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backups")
	k := key(t)
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)

	res, err := backup.Run(ctx, d, dir, k, 30, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.File != "lineup-20270101T080000Z.db.enc" || res.Bytes == 0 || len(res.SHA256) != 64 {
		t.Errorf("Run = %+v", res)
	}
	es, _ := os.ReadDir(dir)
	if len(es) != 1 || es[0].Name() != res.File {
		t.Fatalf("backup directory holds %v, want only the backup", es)
	}
	st, _ := os.Stat(filepath.Join(dir, res.File))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %v, want 0600", st.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, res.File))
	for _, plain := range []string{"SQLite format", "Elder Able", "example.org"} {
		if strings.Contains(string(raw), plain) {
			t.Errorf("backup holds %q in the clear", plain)
		}
	}
	var status, file string
	if err := d.QueryRow(`SELECT status, file FROM backups`).Scan(&status, &file); err != nil || status != "ok" || file != res.File {
		t.Errorf("backups row = %q %q %v", status, file, err)
	}

	want := dump(t, d)
	to := filepath.Join(t.TempDir(), "restored.db")
	got, err := backup.Restore(ctx, filepath.Join(dir, res.File), to, k)
	if err != nil {
		t.Fatal(err)
	}
	latest, _ := db.Latest()
	if got.Version != latest || got.Counts["officers"] == 0 || got.Counts["services"] != 2 {
		t.Errorf("Restore = %+v", got)
	}
	r, err := db.Open(ctx, to)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	restored := dump(t, r)
	// The live database also has the backups row written after the snapshot.
	delete(want, "backups")
	delete(restored, "backups")
	if !reflect.DeepEqual(restored, want) {
		for tb := range want {
			if !reflect.DeepEqual(restored[tb], want[tb]) {
				t.Errorf("table %s differs after restore", tb)
			}
		}
		t.Fatal("restored database differs")
	}

	// Never over an existing file, and never with the wrong key.
	if _, err := backup.Restore(ctx, filepath.Join(dir, res.File), to, k); err == nil {
		t.Error("Restore replaced an existing file")
	}
	other := filepath.Join(t.TempDir(), "other.db")
	if _, err := backup.Restore(ctx, filepath.Join(dir, res.File), other, key(t)); !errors.Is(err, backup.ErrBadFile) {
		t.Errorf("wrong key: err = %v", err)
	}
	if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
		t.Error("a failed restore left a file behind")
	}
	if _, err := os.Stat(other + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Error("a failed restore left its partial file behind")
	}
}

// NFR-3, REC-2, REC-3: local backups older than keepDays are deleted;
// other files are left alone.
func TestPrune(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	dir := t.TempDir()
	k := key(t)
	for _, name := range []string{"lineup-20261130T080000Z.db.enc", "lineup-20261202T080000Z.db.enc", "notes.txt", "lineup-old.db.enc"} {
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600)
	}
	res, err := backup.Run(ctx, d, dir, k, 30, time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.Pruned != 1 {
		t.Errorf("pruned %d, want 1", res.Pruned)
	}
	for name, want := range map[string]bool{
		"lineup-20261130T080000Z.db.enc": false, // 32 days
		"lineup-20261202T080000Z.db.enc": true,  // 30 days
		"notes.txt":                      true,
		"lineup-old.db.enc":              true,
		res.File:                         true,
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if (err == nil) != want {
			t.Errorf("%s: kept = %v, want %v", name, err == nil, want)
		}
	}
	if _, err := backup.Run(ctx, d, dir, k, 31, time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)); err == nil {
		t.Error("kept backups 31 days")
	}
}

// NFR-10: a failed backup is recorded and raises an alert, whose message
// names the step but no path.
func TestRunFailure(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	parent := t.TempDir()
	blocker := filepath.Join(parent, "secret-place")
	os.WriteFile(blocker, []byte("x"), 0o600) // a file where the directory should be
	_, err := backup.Run(ctx, d, filepath.Join(blocker, "backups"), key(t), 30, time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("want an error")
	}
	var msg string
	if err := d.QueryRow(`SELECT error FROM backups WHERE status = 'failed'`).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msg, "make the backup directory: ") || strings.Contains(msg, "secret-place") || strings.Contains(err.Error(), "secret-place") {
		t.Errorf("recorded %q, returned %q", msg, err)
	}
	as, _ := alert.Open(ctx, d)
	if len(as) != 1 || as[0].Kind != alert.BackupFailed || strings.Contains(as[0].Message, "secret-place") {
		t.Errorf("alerts = %+v", as)
	}
}
