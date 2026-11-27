// Package dbtest gives tests a fresh, fully migrated database.
package dbtest

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/seed"
)

// New returns a migrated database in a temporary directory that is
// closed and removed when the test ends.
func New(t testing.TB) *sql.DB {
	t.Helper()
	d, err := db.OpenMigrated(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// Seeded returns a new database loaded with the repository's invented
// seed, testdata/seed.json.
func Seeded(t testing.TB) *sql.DB {
	t.Helper()
	d := New(t)
	f, err := os.Open(filepath.Join(RepoRoot(t), "testdata", "seed.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := seed.Load(context.Background(), d, f); err != nil {
		t.Fatalf("load seed: %v", err)
	}
	return d
}

// RepoRoot is the directory holding go.mod.
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}
