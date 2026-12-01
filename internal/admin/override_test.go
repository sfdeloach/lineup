package admin_test

import (
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
)

// GEN-6, CRC-12: removing a man from a published lineup changes and
// sends nothing until confirmed; confirmed, it is kept in the lineup's
// history, not the audit log (ACC-8, REC-2).
func TestRemoveOfficerConfirm(t *testing.T) {
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(ctx, d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(`UPDATE services SET status = 'published'`)
	as, _ := lineup.Assignments(ctx, d, ss[0].ID)
	w7 := as[0]
	for _, a := range as {
		if a.Position.Code == "W7" {
			w7 = a
		}
	}
	at := eastern("2026-12-24 10:00")
	_, err = admin.RemoveOfficer(ctx, d, ui, w7.ID, 0, false, at)
	var nc *admin.OverrideNeedsConfirm
	if !errors.As(err, &nc) || len(nc.Override.Lines) == 0 {
		t.Fatalf("unconfirmed: %v", err)
	}
	if a, _ := lineup.GetAssignment(ctx, d, w7.ID); a.OfficerID != w7.OfficerID {
		t.Error("changed before confirming")
	}
	if its, _ := outbox.List(ctx, d); len(its) != 0 {
		t.Error("sent before confirming")
	}
	if _, err := admin.RemoveOfficer(ctx, d, ui, w7.ID, 0, true, at); err != nil {
		t.Fatal(err)
	}
	if a, _ := lineup.GetAssignment(ctx, d, w7.ID); a.State != lineup.Open || a.UpdatedBy != admin.UI {
		t.Errorf("W7 = %+v", a)
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 0 {
		t.Errorf("an override went into the audit log: %+v", es)
	}
	// Placing needs no confirming.
	norris, _ := officer.ByName(ctx, d, "Deacon Norris")
	if _, err := admin.PlaceOfficer(ctx, d, ui, w7.ID, norris.ID, at); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ConfirmFor(ctx, d, ui, w7.ID, at); err != nil {
		t.Fatal(err)
	}
}

// NFR-10: alerts are marked seen one at a time or by kind.
func TestAckAlerts(t *testing.T) {
	d := dbtest.New(t)
	at := eastern("2026-12-24 10:00")
	alert.Raise(ctx, d, "a", alert.SendFailed, "a", at)
	alert.Raise(ctx, d, "b", alert.SendFailed, "b", at)
	alert.Raise(ctx, d, "c", alert.JobLate, "c", at)
	if n, err := admin.AckAlertKind(ctx, d, ui, alert.SendFailed, at); err != nil || n != 2 {
		t.Errorf("by kind: %d, %v", n, err)
	}
	as, _ := alert.Open(ctx, d)
	if err := admin.AckAlert(ctx, d, ui, as[0].ID, at); err != nil {
		t.Fatal(err)
	}
	if err := admin.AckAlert(ctx, d, ui, as[0].ID, at); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("twice: %v", err)
	}
}
