package records_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/records"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, lineup.Zone)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func generate(t *testing.T, d *sql.DB, day string) []lineup.Service {
	t.Helper()
	date, err := lineup.ParseDate(day)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := lineup.GenerateMorning(context.Background(), d, date, []string{"09:30", "11:00"})
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

func officerID(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	o, err := officer.ByName(context.Background(), d, name)
	if err != nil {
		t.Fatal(err)
	}
	return o.ID
}

// REC-2: 30 days after the service its lineup is deleted with its
// history, whatever its status; the rotation order stays. Finished
// messages, seen alerts and backup records go after the same time.
func TestPrune(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := at(t, "2027-03-01 12:00") // cut: services before 2027-01-30

	published := generate(t, d, "2027-01-03")
	if _, err := flow.Publish(ctx, d, "2027-01-03", at(t, "2026-12-24 09:00")); err != nil {
		t.Fatal(err)
	}
	cancelled := generate(t, d, "2027-01-10")
	exec(t, d, `UPDATE services SET status = 'cancelled' WHERE date = '2027-01-10'`)
	draft := generate(t, d, "2027-01-17")
	edge := generate(t, d, "2027-01-30") // exactly 30 days: kept
	kept := generate(t, d, "2027-02-07")

	able, baker := officerID(t, d, "Elder Able"), officerID(t, d, "Deacon Baker")
	allen := officerID(t, d, "Pastor Allen")
	old := published[0].ID
	exec(t, d, `INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, '2026-12-25T00:00:00Z')`, old, baker)
	exec(t, d, `INSERT INTO check_ins (service_id, officer_id, at, by) VALUES (?, ?, '2027-01-03T14:00:00Z', 'cli')`, old, able)
	exec(t, d, `INSERT INTO standby (service_id, officer_id, joined_at) VALUES (?, ?, '2027-01-30T00:00:00Z')`, kept[0].ID, baker)

	// Evening services: an old one whose entry goes, a recent one whose stays.
	for _, e := range []struct{ date, occasion string }{{"2027-01-14", "2027-01-evening"}, {"2027-02-11", "2027-02-evening"}} {
		exec(t, d, `INSERT INTO services (date, format, service_no, deacon_team, status, occasion, start_time)
			VALUES (?, 'evening', 1, 'A', 'published', ?, '18:00')`, e.date, e.occasion)
		exec(t, d, `INSERT INTO evening_entries (occasion, preacher_id, guest, entered_at, entered_by)
			VALUES (?, ?, 0, '2027-01-01T00:00:00Z', 'cli')`, e.occasion, allen)
		exec(t, d, `INSERT INTO evening_tes (occasion, officer_id) VALUES (?, ?)`, e.occasion, allen)
	}
	// An entry made ahead for an occasion with no service yet stays.
	exec(t, d, `INSERT INTO evening_entries (occasion, preacher_id, guest, entered_at, entered_by)
		VALUES ('2027-04-evening', NULL, 1, '2027-01-01T00:00:00Z', 'cli')`)

	exec(t, d, `INSERT INTO rotation (officer_id, place) VALUES (?, 1) ON CONFLICT DO NOTHING`, able)
	rotation := count(t, d, `SELECT count(*) FROM rotation`)

	// Messages: old finished ones go; an old queued one and recent ones stay.
	for i, m := range []struct{ status, created string }{
		{"sent", "2027-01-01T00:00:00Z"}, {"failed", "2027-01-01T00:00:00Z"}, {"skipped", "2027-01-01T00:00:00Z"},
		{"queued", "2027-01-01T00:00:00Z"}, {"sent", "2027-02-15T00:00:00Z"},
	} {
		exec(t, d, `INSERT INTO outbox (send_key, channel, kind, officer_id, status, next_attempt_at, created_at)
			VALUES (?, 'email', 'test', ?, ?, ?, ?)`, "test:"+string(rune('a'+i)), able, m.status, m.created, m.created)
	}
	// Alerts: only those raised and seen before the cut go, never the restore reminder.
	for _, a := range []struct{ key, kind, created, acked string }{
		{"a1", "job-failed", "2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z"},
		{"a2", "job-failed", "2027-01-01T00:00:00Z", ""},
		{"a3", "job-failed", "2027-01-01T00:00:00Z", "2027-02-15T00:00:00Z"},
		{"a4", alert.RestoreDue, "2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z"},
	} {
		var acked any
		if a.acked != "" {
			acked = a.acked
		}
		exec(t, d, `INSERT INTO alerts (key, kind, message, created_at, acknowledged_at) VALUES (?, ?, 'm', ?, ?)`,
			a.key, a.kind, a.created, acked)
	}
	exec(t, d, `INSERT INTO backups (started_at, finished_at, status, file, sha256)
		VALUES ('2027-01-01T08:00:00Z', '2027-01-01T08:01:00Z', 'ok', 'a', 'x'),
		       ('2027-02-28T08:00:00Z', '2027-02-28T08:01:00Z', 'failed', '', '')`)

	oldIDs := []int64{published[0].ID, published[1].ID, cancelled[0].ID, draft[0].ID}
	if n := count(t, d, `SELECT count(*) FROM assignments WHERE service_id = ?`, old); n == 0 {
		t.Fatal("fixture: the published lineup has no assignments")
	}
	if n := count(t, d, `SELECT count(*) FROM assignment_events e JOIN assignments a ON a.id = e.assignment_id
		WHERE a.service_id = ?`, old); n == 0 {
		t.Fatal("fixture: the published lineup has no history")
	}

	p, err := records.Prune(ctx, d, 30, now)
	if err != nil {
		t.Fatal(err)
	}
	want := records.Pruned{Services: 7, Evenings: 1, Messages: 3, Alerts: 1, Backups: 1}
	if p != want {
		t.Errorf("Prune = %+v, want %+v", p, want)
	}
	for _, id := range oldIDs {
		for _, q := range []string{
			`SELECT count(*) FROM services WHERE id = ?`,
			`SELECT count(*) FROM assignments WHERE service_id = ?`,
			`SELECT count(*) FROM action_tokens WHERE service_id = ?`,
			`SELECT count(*) FROM openings WHERE service_id = ?`,
			`SELECT count(*) FROM standby WHERE service_id = ?`,
			`SELECT count(*) FROM check_ins WHERE service_id = ?`,
			`SELECT count(*) FROM jobs WHERE service_id = ?`,
		} {
			if n := count(t, d, q, id); n != 0 {
				t.Errorf("service %d: %s = %d, want 0", id, q, n)
			}
		}
	}
	if n := count(t, d, `SELECT count(*) FROM assignment_events WHERE assignment_id NOT IN (SELECT id FROM assignments)`); n != 0 {
		t.Errorf("%d history rows left without their assignment", n)
	}
	for _, s := range append(edge, kept...) {
		if n := count(t, d, `SELECT count(*) FROM assignments WHERE service_id = ?`, s.ID); n == 0 {
			t.Errorf("service %s %d: lineup deleted too early", s.Date, s.ServiceNo)
		}
	}
	if n := count(t, d, `SELECT count(*) FROM standby WHERE service_id = ?`, kept[0].ID); n != 1 {
		t.Errorf("recent standby = %d, want 1", n)
	}
	if n := count(t, d, `SELECT count(*) FROM evening_entries WHERE occasion = '2027-01-evening'`); n != 0 {
		t.Error("old evening entry kept")
	}
	if n := count(t, d, `SELECT count(*) FROM evening_tes WHERE occasion = '2027-01-evening'`); n != 0 {
		t.Error("old evening TEs kept")
	}
	if n := count(t, d, `SELECT count(*) FROM evening_entries WHERE occasion IN ('2027-02-evening', '2027-04-evening')`); n != 2 {
		t.Errorf("recent and future evening entries = %d, want 2", n)
	}
	if n := count(t, d, `SELECT count(*) FROM rotation`); n != rotation {
		t.Errorf("rotation rows = %d, want %d (kept permanently)", n, rotation)
	}
	if n := count(t, d, `SELECT count(*) FROM outbox WHERE kind = 'test'`); n != 2 {
		t.Errorf("messages left = %d, want 2 (old queued, recent sent)", n)
	}
	if n := count(t, d, `SELECT count(*) FROM alerts WHERE key IN ('a2', 'a3', 'a4')`); n != 3 {
		t.Errorf("alerts kept = %d, want 3", n)
	}
	if n := count(t, d, `SELECT count(*) FROM backups`); n != 1 {
		t.Errorf("backups rows = %d, want 1", n)
	}

	// Running again deletes nothing more.
	if p, err := records.Prune(ctx, d, 30, now); err != nil || p != (records.Pruned{}) {
		t.Errorf("second Prune = %+v, %v", p, err)
	}
	if _, err := records.Prune(ctx, d, 0, now); err == nil {
		t.Error("Prune with 0 days: want an error")
	}
}

// REC-3: a person deactivated more than records_days ago loses his
// email, mobile and authenticator app; his name, office and rotation
// place stay, and the audit log says so without the values (ACC-8).
func TestForgetContacts(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := at(t, "2027-03-01 12:00")
	able, archer := officerID(t, d, "Elder Able"), officerID(t, d, "Elder Archer")
	exec(t, d, `INSERT INTO rotation (officer_id, place) VALUES (?, 101), (?, 102)`, able, archer)
	exec(t, d, `INSERT INTO totp (officer_id, sealed, created_at, confirmed_at) VALUES (?, randomblob(57), '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, able)
	for _, n := range []string{"Elder Able", "Elder Archer"} {
		exec(t, d, `UPDATE officers SET active = 0 WHERE name = ?`, n)
	}
	exec(t, d, `UPDATE staff SET active = 0 WHERE name = 'Assistant Ford'`)
	exec(t, d, `UPDATE officers SET deactivated_at = '2027-01-29T12:00:00Z' WHERE name = 'Elder Able'`)   // 31 days
	exec(t, d, `UPDATE officers SET deactivated_at = '2027-01-31T12:00:00Z' WHERE name = 'Elder Archer'`) // 29 days
	exec(t, d, `UPDATE staff SET deactivated_at = '2027-01-01T00:00:00Z' WHERE name = 'Assistant Ford'`)
	// A stop on email (NOT-9) is about the address, so it goes with it.
	exec(t, d, `UPDATE officers SET email_stopped = 'bounce', email_stopped_at = '2027-01-02T00:00:00Z' WHERE name = 'Elder Able'`)

	n, err := records.ForgetContacts(ctx, d, 30, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("ForgetContacts = %d, want 3 (Elder Able, Assistant Ford, and the seed's inactive Deacon Nash)", n)
	}
	o, err := officer.Get(ctx, d, able)
	if err != nil {
		t.Fatal(err)
	}
	if o.Email != "" || o.Mobile != "" || o.ContactDeleted != "2027-03-01T17:00:00Z" || o.Name != "Elder Able" || o.Office != officer.RE ||
		o.EmailStopped != "" || o.EmailStoppedAt != "" {
		t.Errorf("Elder Able after = %+v", o)
	}
	if n := count(t, d, `SELECT count(*) FROM totp WHERE officer_id = ?`, able); n != 0 {
		t.Error("authenticator app kept")
	}
	if n := count(t, d, `SELECT count(*) FROM rotation WHERE officer_id = ?`, able); n != 1 {
		t.Error("rotation place lost (EVE-5)")
	}
	if a, _ := officer.Get(ctx, d, archer); a.Email == "" || a.ContactDeleted != "" {
		t.Errorf("Elder Archer, 29 days: %+v, want untouched", a)
	}
	if n := count(t, d, `SELECT count(*) FROM staff WHERE name = 'Assistant Ford' AND email IS NULL AND contact_deleted_at IS NOT NULL`); n != 1 {
		t.Error("staff member's email kept")
	}
	var detail, actor string
	if err := d.QueryRow(`SELECT detail, actor FROM audit_log WHERE subject_kind = 'officer' AND subject_id = ?
		AND action = 'delete contact details'`, able).Scan(&detail, &actor); err != nil {
		t.Fatalf("audit entry: %v", err)
	}
	if actor != "system" || detail != "email, mobile: deleted after leaving (REC-3)" {
		t.Errorf("audit = %q by %q", detail, actor)
	}
	if n := count(t, d, `SELECT count(*) FROM audit_log WHERE detail LIKE '%@%' OR detail LIKE '%+1%'`); n != 0 {
		t.Error("audit log holds contact details")
	}

	// Done once: running again changes no one.
	if n, err := records.ForgetContacts(ctx, d, 30, now); err != nil || n != 0 {
		t.Errorf("second run = %d, %v; want 0", n, err)
	}
	if n, err := records.ForgetContacts(ctx, d, 30, now.AddDate(0, 0, 2)); err != nil || n != 1 {
		t.Errorf("Archer at 31 days = %d, %v; want 1", n, err)
	}
}
