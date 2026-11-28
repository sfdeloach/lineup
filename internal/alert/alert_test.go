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
