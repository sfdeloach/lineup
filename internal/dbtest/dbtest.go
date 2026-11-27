// Package dbtest gives tests a fresh, fully migrated database.
package dbtest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/sfdeloach/lineup/internal/db"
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
