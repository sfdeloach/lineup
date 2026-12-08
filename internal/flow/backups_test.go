package flow_test

import (
	"context"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/flow"
)

// NFR-3, NFR-10: once backups are being made, the sweep alerts when
// none has succeeded for over a day (once per last good backup), and
// each quarter reminds the administrator to test a restore (once per
// quarter).
func TestBackupAlerts(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	sweep := flow.Sweep(d, nil)
	kinds := func() map[string]int {
		t.Helper()
		as, err := alert.Open(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]int{}
		for _, a := range as {
			m[a.Kind]++
		}
		return m
	}
	now := time.Date(2027, 1, 10, 15, 0, 0, 0, time.UTC)

	// No backup ever recorded: nothing.
	if err := sweep(ctx, now); err != nil {
		t.Fatal(err)
	}
	if k := kinds(); k[alert.BackupMissed]+k[alert.RestoreDue] != 0 {
		t.Fatalf("before any backup: %v", k)
	}

	if _, err := d.Exec(`INSERT INTO backups (started_at, finished_at, status, file, sha256)
		VALUES ('2027-01-10T08:00:00Z', '2027-01-10T08:01:00Z', 'ok', 'b', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := sweep(ctx, now); err != nil {
		t.Fatal(err)
	}
	if k := kinds(); k[alert.BackupMissed] != 0 || k[alert.RestoreDue] != 1 {
		t.Fatalf("fresh backup: %v, want only the Q1 restore reminder", k)
	}

	// 26 hours on, nothing newer: one alert, however often the sweep runs.
	later := time.Date(2027, 1, 11, 10, 2, 0, 0, time.UTC)
	for range 3 {
		if err := sweep(ctx, later); err != nil {
			t.Fatal(err)
		}
	}
	if k := kinds(); k[alert.BackupMissed] != 1 || k[alert.RestoreDue] != 1 {
		t.Fatalf("missed: %v", k)
	}

	// Next quarter: a new reminder.
	if _, err := d.Exec(`INSERT INTO backups (started_at, finished_at, status, file, sha256)
		VALUES ('2027-04-02T08:00:00Z', '2027-04-02T08:01:00Z', 'ok', 'c', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := sweep(ctx, time.Date(2027, 4, 2, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if k := kinds(); k[alert.RestoreDue] != 2 || k[alert.BackupMissed] != 1 {
		t.Fatalf("Q2: %v", k)
	}
}

// REC-2, REC-3: the sweep deletes old lineups and departed people's
// contact details with the records_days setting.
func TestSweepRecords(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	if _, err := d.Exec(`UPDATE officers SET active = 0, deactivated_at = '2027-01-01T00:00:00Z' WHERE name = 'Elder Able'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO services (date, format, service_no, deacon_team, status, start_time)
		VALUES ('2027-01-03', 'morning', 1, 'A', 'cancelled', '09:30')`); err != nil {
		t.Fatal(err)
	}
	if err := flow.Sweep(d, nil)(ctx, time.Date(2027, 2, 5, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	var services, emails int
	d.QueryRow(`SELECT count(*) FROM services WHERE date = '2027-01-03'`).Scan(&services)
	d.QueryRow(`SELECT count(*) FROM officers WHERE name = 'Elder Able' AND email IS NOT NULL`).Scan(&emails)
	if services != 0 || emails != 0 {
		t.Errorf("after the sweep: %d old services, %d emails kept; want 0, 0", services, emails)
	}
}
