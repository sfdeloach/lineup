package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/db"
)

const stamp = "2006-01-02T15:04:05Z"

// fileStamp names a backup by when it was made (UTC):
// lineup-20270103T080000Z.db.enc.
const fileStamp = "20060102T150405Z"

var fileName = regexp.MustCompile(`^lineup-(\d{8}T\d{6}Z)\.db\.enc$`)

// Result is one backup made.
type Result struct {
	File   string // base name in the backup directory
	Bytes  int64
	SHA256 string // of the encrypted file, hex
	Pruned int    // older local backups deleted
}

// Run makes one backup of the database d into dir (NFR-3):
//
//  1. a snapshot with VACUUM INTO, to a file only its owner can read,
//     deleted when Run returns;
//  2. PRAGMA integrity_check on the snapshot;
//  3. the snapshot encrypted with k to lineup-<UTC time>.db.enc,
//     written under a temporary name, synced and renamed, so a backup
//     file is always whole;
//  4. local backups older than keepDays deleted (REC-2, REC-3).
//
// Each run is recorded in the backups table. A failure is recorded and
// raises an alert (NFR-10); its message names the step, never the key
// or a path.
func Run(ctx context.Context, d *sql.DB, dir string, k Key, keepDays int, now time.Time) (Result, error) {
	res, err := run(ctx, d, dir, k, keepDays, now)
	finished := time.Now().UTC()
	if finished.Before(now) {
		finished = now.UTC() // a test's clock
	}
	if err != nil {
		msg := clean(err, dir)
		if _, rerr := d.ExecContext(ctx, `INSERT INTO backups (started_at, finished_at, status, error)
			VALUES (?, ?, 'failed', ?)`, now.UTC().Format(stamp), finished.Format(stamp), msg); rerr != nil {
			return res, errors.Join(err, rerr)
		}
		if _, rerr := alert.Raise(ctx, d, "backup-failed:"+now.UTC().Format(stamp), alert.BackupFailed,
			"Last night's backup failed: "+msg+". Check the server, then run `lineup backup` again.", now); rerr != nil {
			return res, errors.Join(err, rerr)
		}
		return res, errors.New(msg)
	}
	_, err = d.ExecContext(ctx, `INSERT INTO backups (started_at, finished_at, status, file, bytes, sha256)
		VALUES (?, ?, 'ok', ?, ?, ?)`, now.UTC().Format(stamp), finished.Format(stamp), res.File, res.Bytes, res.SHA256)
	return res, err
}

// stepError names the step that failed.
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func step(name string, err error) error {
	if err == nil {
		return nil
	}
	return &stepError{name, err}
}

// clean makes an error safe to store and show: the step and the cause,
// without the file paths an *fs.PathError carries.
func clean(err error, dir string) string {
	var se *stepError
	name := ""
	if errors.As(err, &se) {
		name, err = se.step+": ", se.err
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	msg := err.Error()
	if dir != "" {
		msg = strings.ReplaceAll(msg, dir, "the backup directory")
	}
	return name + msg
}

func run(ctx context.Context, d *sql.DB, dir string, k Key, keepDays int, now time.Time) (Result, error) {
	var res Result
	if keepDays < 1 || keepDays > 30 {
		return res, step("check settings", fmt.Errorf("keep backups 1 to 30 days, not %d", keepDays))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, step("make the backup directory", err)
	}
	name := "lineup-" + now.UTC().Format(fileStamp) + ".db.enc"
	final := filepath.Join(dir, name)
	if _, err := os.Stat(final); err == nil {
		return res, step("name the backup", errors.New("a backup made at the same second exists"))
	}

	plain := filepath.Join(dir, "."+name+".snapshot")
	defer os.Remove(plain)
	if err := Snapshot(ctx, d, plain); err != nil {
		return res, err
	}

	tmp := final + ".tmp"
	defer os.Remove(tmp)
	in, err := os.Open(plain)
	if err != nil {
		return res, step("encrypt", err)
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res, step("encrypt", err)
	}
	h := sha256.New()
	cw := &counter{w: io.MultiWriter(out, h)}
	if err := Encrypt(cw, in, k); err != nil {
		out.Close()
		return res, step("encrypt", err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return res, step("encrypt", err)
	}
	if err := out.Close(); err != nil {
		return res, step("encrypt", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return res, step("encrypt", err)
	}
	syncDir(dir)
	res.File, res.Bytes, res.SHA256 = name, cw.n, hex.EncodeToString(h.Sum(nil))

	n, err := Prune(dir, keepDays, now)
	res.Pruned = n
	return res, step("delete old backups", err)
}

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		f.Sync()
		f.Close()
	}
}

// Snapshot copies the live database to path with VACUUM INTO, a
// consistent copy taken while Lineup keeps running, and checks the copy
// with PRAGMA integrity_check. The file is created first, readable by
// its owner only, as it holds contact details unencrypted.
func Snapshot(ctx context.Context, d *sql.DB, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return step("snapshot", err)
	}
	f.Close()
	if _, err := d.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return step("snapshot", err)
	}
	return step("check the snapshot", check(ctx, path))
}

// check opens a database file read-only and runs PRAGMA integrity_check.
func check(ctx context.Context, path string) error {
	c, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer c.Close()
	var got string
	if err := c.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&got); err != nil {
		return err
	}
	if got != "ok" {
		return fmt.Errorf("integrity check: %s", got)
	}
	return nil
}

// Prune deletes the backups in dir made more than keepDays ago. Only
// files named as Run names them are touched.
func Prune(dir string, keepDays int, now time.Time) (int, error) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	cut := now.UTC().AddDate(0, 0, -keepDays)
	n := 0
	for _, e := range es {
		m := fileName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		t, err := time.Parse(fileStamp, m[1])
		if err != nil || !t.Before(cut) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Restored describes a restored database.
type Restored struct {
	Version int              // its schema version (newest migration applied)
	Counts  map[string]int64 // rows in its main tables
}

// RestoreTables are the tables Restore counts, for a quick look that the
// restore holds what is expected.
var RestoreTables = []string{"officers", "staff", "services", "assignments", "rotation", "outbox", "audit_log", "backups"}

// Restore decrypts the backup at from with k into a new database file
// at to (NFR-3). It never replaces an existing file: restore into a new
// path, check it, then stop Lineup and move it into place (the
// runbook). The result must pass PRAGMA integrity_check and have a
// schema this build knows; an older one is migrated when Lineup opens
// it. It is written under a temporary name and renamed only once it
// passes.
func Restore(ctx context.Context, from, to string, k Key) (Restored, error) {
	var r Restored
	if _, err := os.Stat(to); err == nil {
		return r, fmt.Errorf("restore: %s exists; restore into a new file", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return r, err
	}
	in, err := os.Open(from)
	if err != nil {
		return r, err
	}
	defer in.Close()
	tmp := to + ".partial"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return r, err
	}
	defer os.Remove(tmp)
	if err := Decrypt(out, in, k); err != nil {
		out.Close()
		return r, err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return r, err
	}
	if err := out.Close(); err != nil {
		return r, err
	}
	if err := check(ctx, tmp); err != nil {
		return r, fmt.Errorf("restore: %w", err)
	}

	c, err := sql.Open("sqlite", "file:"+tmp+"?mode=ro")
	if err != nil {
		return r, err
	}
	defer c.Close()
	if err := c.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&r.Version); err != nil {
		return r, fmt.Errorf("restore: not a Lineup database: %w", err)
	}
	latest, err := db.Latest()
	if err != nil {
		return r, err
	}
	if r.Version > latest {
		return r, fmt.Errorf("restore: the backup's schema (%d) is newer than this build's (%d): restore it with a newer Lineup", r.Version, latest)
	}
	r.Counts = map[string]int64{}
	for _, t := range RestoreTables {
		var n int64
		// A backup older than a table simply lacks it.
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM `+t).Scan(&n); err == nil {
			r.Counts[t] = n
		}
	}
	c.Close()
	if err := os.Rename(tmp, to); err != nil {
		return r, err
	}
	return r, nil
}
