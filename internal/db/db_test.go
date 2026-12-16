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

// ACC-8: rebuilding the audit log for the roster and calendar kinds
// keeps its rows.
func TestAuditKindsMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrateTo(ctx, d, 17); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO audit_log (id, at, actor, subject_kind, subject_id, subject_name, action, detail)
		VALUES (3, '2026-11-29T12:00:00Z', 'admin-ui', 'officer', 7, 'Elder Able', 'update', 'name: a → b')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM audit_log
		WHERE id = 3 AND subject_name = 'Elder Able' AND detail = 'name: a → b'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("row kept: %d %v", n, err)
	}
	for _, kind := range []string{"roster", "calendar"} {
		if _, err := d.ExecContext(ctx, `INSERT INTO audit_log (at, actor, subject_kind, subject_name, action)
			VALUES ('2026-11-29T12:00:00Z', 'admin-ui', ?, 'x', 'save')`, kind); err != nil {
			t.Errorf("%s refused: %v", kind, err)
		}
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO audit_log (at, actor, subject_kind, subject_name, action)
		VALUES ('2026-11-29T12:00:00Z', 'admin-ui', 'lineup', 'x', 'save')`); err == nil {
		t.Error("lineup kind accepted: lineup changes stay with the lineup")
	}
}

// CAL-3, CAL-5: rebuilding services keeps every service and everything
// that refers to one, leaves foreign keys on, and lets a cancelled
// service's date be used again.
func TestServicesMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrateTo(ctx, d, 18); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO officers (id, name, office, email) VALUES (7, 'Elder Able', 'RE', 'elder.able@example.org');
		INSERT INTO services (id, date, format, service_no, deacon_team, status, start_time, day_of_lead_id, frozen_at)
		VALUES (4, '2027-01-03', 'morning', 1, 'A', 'cancelled', '09:30', 7, '2027-01-01T22:00:00Z');
		INSERT INTO assignments (id, service_id, position_id, officer_id, state, updated_by)
		VALUES (9, 4, (SELECT id FROM positions WHERE code = 'L1'), 7, 'assigned', 'test');
		INSERT INTO jobs (key, kind, seq, service_id, due_at) VALUES ('publish:svc:4', 'publish', 1, 4, 'x');
		INSERT INTO standby (service_id, officer_id, joined_at) VALUES (4, 7, 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM services WHERE id = 4 AND start_time = '09:30'
		AND day_of_lead_id = 7 AND frozen_at IS NOT NULL AND status = 'cancelled' AND occasion IS NULL)
		+ (SELECT count(*) FROM assignments WHERE service_id = 4) + (SELECT count(*) FROM jobs WHERE service_id = 4)
		+ (SELECT count(*) FROM standby WHERE service_id = 4)`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("rows kept: %d of 4, %v", n, err)
	}
	var fk int
	if err := d.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d after the migration, %v", fk, err)
	}
	// The cancelled service no longer holds its date; a live one does.
	ins := `INSERT INTO services (date, format, service_no, deacon_team) VALUES ('2027-01-03', 'morning', 1, 'A')`
	if _, err := d.ExecContext(ctx, ins); err != nil {
		t.Errorf("date of a cancelled service refused: %v", err)
	}
	if _, err := d.ExecContext(ctx, ins); err == nil {
		t.Error("two live services in one slot accepted")
	}
	// The recreated standby trigger still works.
	if _, err := d.ExecContext(ctx, `INSERT INTO officers (id, name, office, email) VALUES (8, 'Pastor Chen', 'TE', 'te@example.org');
		INSERT INTO standby (service_id, officer_id, joined_at) VALUES (4, 8, 'x')`); err == nil {
		t.Error("a TE joined morning standby")
	}
	// Deleting a service still cascades: foreign keys are enforced.
	if _, err := d.ExecContext(ctx, `DELETE FROM services WHERE id = 4`); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = 4`).Scan(&n); err != nil || n != 0 {
		t.Errorf("assignments left after deleting the service: %d", n)
	}
}

// ACC-6: sealing secrets at rest removes every app set up before, with
// its recovery codes, and sends sessions back to the app step.
func TestTOTPSealedMigrationResets(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "lineup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrateTo(ctx, d, 34); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO staff (id, name, email) VALUES (2, 'Admin Avery', 'admin.avery@example.org');
		INSERT INTO totp (staff_id, secret, created_at, confirmed_at) VALUES (2, randomblob(20), 'x', 'x');
		INSERT INTO recovery_codes (staff_id, code_hash, created_at) VALUES (2, randomblob(32), 'x');
		INSERT INTO sessions (token_hash, staff_id, created_at, last_seen_at, expires_at, mfa_at)
		VALUES (randomblob(32), 2, 'x', 'x', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	var apps, codes, sessions, past int
	d.QueryRow(`SELECT (SELECT count(*) FROM totp), (SELECT count(*) FROM recovery_codes),
		(SELECT count(*) FROM sessions), (SELECT count(*) FROM sessions WHERE mfa_at IS NOT NULL)`).
		Scan(&apps, &codes, &sessions, &past)
	if apps != 0 || codes != 0 || sessions != 1 || past != 0 {
		t.Errorf("after migration: %d apps, %d codes, %d sessions (%d past the app step)", apps, codes, sessions, past)
	}
	for _, n := range []int{56, 57, 58} {
		_, err := d.Exec(`INSERT INTO totp (staff_id, sealed, created_at) VALUES (2, randomblob(?), 'x')`, n)
		if (err == nil) != (n == 57) {
			t.Errorf("sealed of %d bytes: err = %v", n, err)
		}
	}
}
