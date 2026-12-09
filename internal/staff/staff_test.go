package staff_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/staff"
)

func TestValidate(t *testing.T) {
	if err := (staff.Staff{Name: "Assistant Quinn", Email: "assistant.quinn@example.org"}).Validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, s := range map[string]staff.Staff{
		"blank name":      {Name: " ", Email: "a@example.org"},
		"bad email":       {Name: "X", Email: "nope"},
		"email with name": {Name: "X", Email: "X <a@example.org>"},
	} {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// OFF-1, NFR-4: staff hold a name, email and active flag only.
func TestCreateGetList(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Quinn", Active: true, Email: "assistant.quinn@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := staff.Get(ctx, d, s.ID); err != nil || got != s {
		t.Errorf("Get = %+v, %v; want %+v", got, err, s)
	}
	if got, err := staff.ByName(ctx, d, "Assistant Quinn"); err != nil || got != s {
		t.Errorf("ByName = %+v, %v", got, err)
	}
	if _, err := staff.Get(ctx, d, 999); !errors.Is(err, staff.ErrNotFound) {
		t.Errorf("missing: err = %v", err)
	}
	if err := staff.SetActive(ctx, d, s.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := staff.SetActive(ctx, d, 999, false); !errors.Is(err, staff.ErrNotFound) {
		t.Errorf("SetActive missing: err = %v", err)
	}
	ss, err := staff.List(ctx, d)
	if err != nil || len(ss) != 1 || ss[0].Active {
		t.Errorf("List = %+v, %v", ss, err)
	}
}

// An email address belongs to one person across officers and staff,
// ignoring case, on insert and on update.
func TestEmailUniqueAcrossOfficersAndStaff(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Able", Office: officer.RE, Active: true, Email: "elder.able@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Quinn", Active: true, Email: "Elder.Able@example.org"}); err == nil {
		t.Error("staff with an officer's email: want error")
	}
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Quinn", Active: true, Email: "assistant.quinn@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Archer", Office: officer.RE, Active: true, Email: "ASSISTANT.QUINN@example.org"}); err == nil {
		t.Error("officer with a staff email: want error")
	}
	if _, err := d.ExecContext(ctx, `UPDATE officers SET email = 'assistant.quinn@example.org' WHERE id = ?`, o.ID); err == nil {
		t.Error("officer email updated to a staff email: want error")
	}
	if _, err := d.ExecContext(ctx, `UPDATE staff SET email = 'elder.able@example.org' WHERE id = ?`, s.ID); err == nil {
		t.Error("staff email updated to an officer email: want error")
	}
}

// OFF-1: Update stores a staff member's name and email; an email an
// officer uses is refused as a field problem.
func TestUpdate(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	s, err := staff.ByName(ctx, d, "Assistant Ford")
	if err != nil {
		t.Fatal(err)
	}
	s.Name, s.Email = "Assistant Fordham", "assistant.fordham@example.org"
	got, err := staff.Update(ctx, d, s)
	if err != nil || got.Name != "Assistant Fordham" || got.Email != "assistant.fordham@example.org" {
		t.Fatalf("Update = %+v, %v", got, err)
	}
	o, err := officer.ByName(ctx, d, "Elder Able")
	if err != nil {
		t.Fatal(err)
	}
	s.Email = o.Email
	_, err = staff.Update(ctx, d, s)
	var ce *check.Error
	if !errors.As(err, &ce) || ce.Problems["email"] == "" {
		t.Errorf("officer's email: err = %v", err)
	}
}

// REC-3: staff are stamped when deactivated, and can't be reactivated
// once their email is deleted until a new one is entered.
func TestDeactivatedStamp(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Quinn", Active: true, Email: "assistant.quinn@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if err := staff.SetActive(ctx, d, s.ID, false); err != nil {
		t.Fatal(err)
	}
	var stamped bool
	if err := d.QueryRow(`SELECT deactivated_at IS NOT NULL FROM staff WHERE id = ?`, s.ID).Scan(&stamped); err != nil || !stamped {
		t.Fatalf("deactivated_at stamped = %v, %v", stamped, err)
	}
	if _, err := d.Exec(`UPDATE staff SET email = NULL, contact_deleted_at = '2027-01-01T00:00:00Z' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := staff.Get(ctx, d, s.ID); err != nil || got.Email != "" || got.ContactDeleted == "" {
		t.Errorf("after deletion: %+v, %v", got, err)
	}
	if err := staff.SetActive(ctx, d, s.ID, true); !errors.Is(err, officer.ErrNoEmail) {
		t.Fatalf("reactivate without email: err = %v, want officer.ErrNoEmail", err)
	}
}

// NOT-9: as for officers.
func TestEmailStopped(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Ford", Active: true, Email: "ford@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE staff SET email_stopped = 'complaint', email_stopped_at = '2027-01-01T00:00:00Z' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := staff.Get(ctx, d, s.ID); got.EmailStopped != "complaint" {
		t.Fatalf("stopped: %+v", got)
	}
	if ok, err := staff.ResumeEmail(ctx, d, s.ID); !ok || err != nil {
		t.Errorf("resume = %v, %v", ok, err)
	}
	if _, err := d.Exec(`UPDATE staff SET email_stopped = 'bounce' WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	s.Email = "ford.new@example.org"
	if got, err := staff.Update(ctx, d, s); err != nil || got.EmailStopped != "" {
		t.Errorf("after a new address: %+v, %v", got, err)
	}
}
