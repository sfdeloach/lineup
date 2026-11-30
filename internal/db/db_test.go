package db

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrateFreshAndIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lineup.db")

	d, err := OpenMigrated(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	countApplied := func() int {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := countApplied(); got != len(ms) {
		t.Fatalf("applied %d migrations, want %d", got, len(ms))
	}

	// Running again, on the same handle and after reopening, is a no-op.
	if err := Migrate(ctx, d); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	d.Close()
	d, err = OpenMigrated(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close()
	if got := countApplied(); got != len(ms) {
		t.Fatalf("after re-run: %d migrations recorded, want %d", got, len(ms))
	}
}

func TestOpenPragmas(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var mode string
	if err := d.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	var fk int
	if err := d.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
}

func TestMigrationNamesValid(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range ms {
		if m.version != i+1 {
			t.Errorf("migration %s has version %d, want %d (no gaps)", m.name, m.version, i+1)
		}
	}
}

// NOT-13, NFR-7: rebuilding the outbox for any recipient (0009) keeps
// every row as it was, so nothing queued is lost and nothing sent is
// sent again.
func TestOutboxRecipientsMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrateTo(ctx, d, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO officers (id, name, office, email) VALUES (7, 'Elder Able', 'RE', 'elder.able@example.org');
		INSERT INTO outbox (id, send_key, channel, kind, officer_id, payload, status, attempts, next_attempt_at)
		VALUES (1, 'assigned:1:7', 'email', 'assigned', 7, '{"assignment_id":1}', 'queued', 0, '2027-01-01T00:00:00Z');
		INSERT INTO outbox (id, send_key, channel, kind, officer_id, status, attempts, next_attempt_at,
		                    provider_message_id, sent_at)
		VALUES (2, 'assigned:2:7', 'email', 'assigned', 7, 'sent', 1, '2027-01-01T00:00:00Z',
		        '<1@example.org>', '2027-01-01T00:00:05Z')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}

	type row struct {
		key, status, provider, payload string
		officer                        int64
		staff                          *int64
		attempts                       int
	}
	rows, err := d.QueryContext(ctx, `SELECT send_key, status, coalesce(provider_message_id, ''), payload,
		officer_id, staff_id, attempts FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.status, &r.provider, &r.payload, &r.officer, &r.staff, &r.attempts); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		got[0] != (row{"assigned:1:7", "queued", "", `{"assignment_id":1}`, 7, nil, 0}) ||
		got[1] != (row{"assigned:2:7", "sent", "<1@example.org>", "{}", 7, nil, 1}) {
		t.Errorf("rows after migration = %+v", got)
	}

	// Exactly one recipient (NOT-6).
	if _, err := d.ExecContext(ctx, `INSERT INTO outbox (send_key, channel, kind, next_attempt_at)
		VALUES ('none', 'email', 'x', '2027-01-01T00:00:00Z')`); err == nil {
		t.Error("outbox row with no recipient accepted")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO staff (id, name, email) VALUES (3, 'Assistant Quinn', 'assistant.quinn@example.org');
		INSERT INTO outbox (send_key, channel, kind, officer_id, staff_id, next_attempt_at)
		VALUES ('both', 'email', 'x', 7, 3, '2027-01-01T00:00:00Z')`); err == nil {
		t.Error("outbox row with two recipients accepted")
	}
}

// ACC-5: rebuilding the link tokens (0013) keeps every token as it was,
// so links already emailed still work, and names each token's service.
func TestTokensMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrateTo(ctx, d, 12); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO officers (id, name, office, email) VALUES (7, 'Elder Able', 'RE', 'elder.able@example.org');
		INSERT INTO services (id, date, format, service_no, deacon_team) VALUES (4, '2027-01-03', 'morning', 1, 'A');
		INSERT INTO assignments (id, service_id, position_id, officer_id, state, updated_by)
		VALUES (9, 4, (SELECT id FROM positions WHERE code = 'L1'), 7, 'assigned', 'test');
		INSERT INTO action_tokens (id, token_hash, assignment_id, officer_id, action, expires_at, used_at)
		VALUES (1, zeroblob(32), 9, 7, 'confirm', '2027-01-03T14:30:00Z', '2027-01-01T00:00:00Z'),
		       (2, randomblob(32), 9, 7, 'release', '2027-01-03T14:30:00Z', NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	type row struct {
		id, service, assignment, officer int64
		action, expires                  string
		used                             bool
	}
	rows, err := d.QueryContext(ctx, `SELECT id, service_id, assignment_id, officer_id, action, expires_at,
		used_at IS NOT NULL FROM action_tokens ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.service, &r.assignment, &r.officer, &r.action, &r.expires, &r.used); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		got[0] != (row{1, 4, 9, 7, "confirm", "2027-01-03T14:30:00Z", true}) ||
		got[1] != (row{2, 4, 9, 7, "release", "2027-01-03T14:30:00Z", false}) {
		t.Errorf("rows after migration = %+v", got)
	}

	// A position's token must be in that position's service.
	if _, err := d.ExecContext(ctx, `INSERT INTO services (id, date, format, service_no, deacon_team)
		VALUES (5, '2027-01-03', 'morning', 2, 'A');
		INSERT INTO action_tokens (token_hash, service_id, assignment_id, officer_id, action, expires_at)
		VALUES (randomblob(32), 5, 9, 7, 'claim', '2027-01-03T14:30:00Z')`); err == nil {
		t.Error("token for an assignment in another service accepted")
	}
}
