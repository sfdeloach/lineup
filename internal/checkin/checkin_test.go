package checkin_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/checkin"
	"github.com/sfdeloach/lineup/internal/dbtest"
)

func service(t *testing.T, d *sql.DB, date, format, status string, rotated bool) int64 {
	t.Helper()
	var at any
	if rotated {
		at = "2027-01-17T23:00:00Z"
	}
	r, err := d.Exec(`INSERT INTO services (date, start_time, format, service_no, deacon_team, status, rotated_at)
		VALUES (?, '18:00', ?, 1, 'A', ?, ?)`, date, format, status, at)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	return id
}

func officer(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(`SELECT id FROM officers WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// DAY-2: one mark per man per service, set and cleared.
func TestMarkClear(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	sid := service(t, d, "2027-01-03", "morning", "published", false)
	able, baker := officer(t, d, "Elder Able"), officer(t, d, "Deacon Baker")
	now := time.Date(2027, 1, 3, 14, 0, 0, 0, time.UTC)

	if any, err := checkin.Any(ctx, d, sid); err != nil || any {
		t.Fatalf("Any before marks = %v %v", any, err)
	}
	for range 2 { // marking twice keeps one mark
		if err := checkin.Mark(ctx, d, sid, able, "officer:5", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkin.Mark(ctx, d, sid, baker, "officer:5", now); err != nil {
		t.Fatal(err)
	}
	here, err := checkin.ForService(ctx, d, sid)
	if err != nil || len(here) != 2 || !here[able] || !here[baker] {
		t.Fatalf("ForService = %v %v", here, err)
	}
	if err := checkin.Clear(ctx, d, sid, able); err != nil {
		t.Fatal(err)
	}
	if err := checkin.Clear(ctx, d, sid, able); err != nil { // clearing again is fine
		t.Fatal(err)
	}
	here, _ = checkin.ForService(ctx, d, sid)
	if len(here) != 1 || !here[baker] {
		t.Errorf("after clear = %v", here)
	}
	if any, _ := checkin.Any(ctx, d, sid); !any {
		t.Error("Any = false with a mark")
	}
}

// DAY-5: marks are kept only for the day of the service; an evening
// service's stay until the rotation has counted them (EVE-4).
func TestPrune(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	able := officer(t, d, "Elder Able")
	now := time.Date(2027, 1, 18, 5, 0, 0, 0, time.UTC)
	past := service(t, d, "2027-01-17", "morning", "published", false)
	today := service(t, d, "2027-01-18", "morning", "published", false)
	unrotated := service(t, d, "2027-01-17", "evening", "published", false)
	rotated := service(t, d, "2027-01-10", "evening", "published", true)
	cancelled := service(t, d, "2027-01-16", "evening", "cancelled", false)
	for _, sid := range []int64{past, today, unrotated, rotated, cancelled} {
		if err := checkin.Mark(ctx, d, sid, able, "officer:5", now); err != nil {
			t.Fatal(err)
		}
	}
	n, err := checkin.Prune(ctx, d, "2027-01-18")
	if err != nil || n != 3 {
		t.Fatalf("Prune = %d %v, want 3", n, err)
	}
	for sid, want := range map[int64]bool{past: false, today: true, unrotated: true, rotated: false, cancelled: false} {
		if any, _ := checkin.Any(ctx, d, sid); any != want {
			t.Errorf("service %d kept = %v, want %v", sid, any, want)
		}
	}
}
