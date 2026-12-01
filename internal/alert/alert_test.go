package alert_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dbtest"
)

// NFR-10: an alert is raised once per cause and stays open until seen.
func TestRaiseOpenAck(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	for i, want := range []bool{true, false} {
		ok, err := alert.Raise(ctx, d, "job-late:publish:svc:1", alert.JobLate, "publish ran late", now)
		if err != nil || ok != want {
			t.Errorf("raise %d: %v, %v; want %v", i, ok, err, want)
		}
	}
	alert.Raise(ctx, d, "job-failed:deadline:svc:1", alert.JobFailed, "deadline failed", now)
	as, err := alert.Open(ctx, d)
	if err != nil || len(as) != 2 || as[0].Kind != alert.JobLate || !as[0].CreatedAt.Equal(now) {
		t.Fatalf("open: %+v, %v", as, err)
	}
	if err := alert.Ack(ctx, d, as[0].ID, "cli", now); err != nil {
		t.Fatal(err)
	}
	if err := alert.Ack(ctx, d, as[0].ID, "cli", now); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("second ack: %v", err)
	}
	if as, _ := alert.Open(ctx, d); len(as) != 1 || as[0].Kind != alert.JobFailed {
		t.Errorf("after ack: %+v", as)
	}
	// An acknowledged cause isn't raised again.
	if ok, _ := alert.Raise(ctx, d, "job-late:publish:svc:1", alert.JobLate, "again", now); ok {
		t.Error("acknowledged alert raised again")
	}
}

// AckKey closes the open alerts for one cause, by key prefix, only.
func TestAckKey(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	for _, k := range []string{"evening-extra:7:1", "evening-extra:7:2", "evening-extra:71:1"} {
		if _, err := alert.Raise(ctx, d, k, alert.Evening, "x", now); err != nil {
			t.Fatal(err)
		}
	}
	n, err := alert.AckKey(ctx, d, "evening-extra:7:", "admin-ui", now)
	if err != nil || n != 2 {
		t.Fatalf("AckKey = %d, %v; want 2", n, err)
	}
	if as, _ := alert.Open(ctx, d); len(as) != 1 || as[0].Key != "evening-extra:71:1" {
		t.Errorf("open after AckKey: %+v", as)
	}
}

// AckKind closes every open alert of one kind; Recent lists them.
func TestAckKindRecent(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	alert.Raise(ctx, d, "a", alert.SendFailed, "a", now)
	alert.Raise(ctx, d, "b", alert.SendFailed, "b", now)
	alert.Raise(ctx, d, "c", alert.JobLate, "c", now)
	n, err := alert.AckKind(ctx, d, alert.SendFailed, "admin-ui", now.Add(time.Minute))
	if err != nil || n != 2 {
		t.Fatalf("AckKind = %d, %v", n, err)
	}
	if as, _ := alert.Open(ctx, d); len(as) != 1 || as[0].Key != "c" {
		t.Errorf("open: %+v", as)
	}
	rs, err := alert.Recent(ctx, d, 1)
	if err != nil || len(rs) != 1 || rs[0].AckedBy != "admin-ui" || !rs[0].AckedAt.Equal(now.Add(time.Minute)) {
		t.Errorf("recent: %+v, %v", rs, err)
	}
}

// NFR-10: a digest lists each open alert once.
func TestUnemailed(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	alert.Raise(ctx, d, "a", alert.JobLate, "a", now)
	alert.Raise(ctx, d, "b", alert.JobLate, "b", now)
	as, _ := alert.Unemailed(ctx, d)
	if len(as) != 2 {
		t.Fatalf("unemailed: %+v", as)
	}
	if err := alert.MarkEmailed(ctx, d, []int64{as[0].ID}, now); err != nil {
		t.Fatal(err)
	}
	alert.Ack(ctx, d, as[1].ID, "x", now)
	if as, _ := alert.Unemailed(ctx, d); len(as) != 0 {
		t.Errorf("after: %+v", as)
	}
	if got, _ := alert.OpenOf(ctx, d, []int64{1, 2}); len(got) != 1 || got[0].Key != "a" {
		t.Errorf("OpenOf: %+v", got)
	}
}
