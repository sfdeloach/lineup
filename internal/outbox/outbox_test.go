package outbox_test

import (
	"context"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

var now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

// NOT-13, NFR-7: an item is queued once per send key.
func TestEnqueueOncePerSendKey(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	o, err := officer.ByName(ctx, d, "Elder Able")
	if err != nil {
		t.Fatal(err)
	}
	it := outbox.Item{SendKey: "test:1", Kind: "assigned", To: person.OfficerRef(o.ID), Payload: []byte(`{"assignment_id":1}`)}
	for i, want := range []bool{true, false, false} {
		got, err := outbox.Enqueue(ctx, d, it, now)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("enqueue %d: inserted = %v, want %v", i, got, want)
		}
	}
	its, err := outbox.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(its) != 1 {
		t.Fatalf("%d items, want 1", len(its))
	}
	got := its[0]
	if got.Channel != outbox.Email || got.Status != outbox.Queued || got.Attempts != 0 || got.To != person.OfficerRef(o.ID) {
		t.Errorf("item = %+v", got)
	}
}

func TestEnqueueRequiresFields(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	for name, it := range map[string]outbox.Item{
		"no key":       {Kind: "assigned", To: person.OfficerRef(1)},
		"no kind":      {SendKey: "k", To: person.OfficerRef(1)},
		"no recipient": {SendKey: "k", Kind: "assigned"},
	} {
		if _, err := outbox.Enqueue(ctx, d, it, now); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := outbox.Enqueue(ctx, d, outbox.Item{SendKey: "k", Kind: "x", To: person.OfficerRef(1), Channel: "pigeon"}, now); err == nil {
		t.Error("unknown channel: want error")
	}
}

// NOT-9: each failed item, and each sent item SES reported, is listed
// for an alert until marked.
func TestUnalerted(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	o, _ := officer.ByName(ctx, d, "Elder Able")
	for _, k := range []string{"f:1", "f:2", "f:3", "s:1", "s:2"} {
		if _, err := outbox.Enqueue(ctx, d, outbox.Item{SendKey: k, Kind: "assigned", To: person.OfficerRef(o.ID)}, now); err != nil {
			t.Fatal(err)
		}
	}
	d.ExecContext(ctx, `UPDATE outbox SET status = 'failed' WHERE send_key IN ('f:1', 'f:2')`)
	d.ExecContext(ctx, `UPDATE outbox SET status = 'sent' WHERE send_key IN ('s:1', 's:2')`)
	d.ExecContext(ctx, `UPDATE outbox SET report = 'complaint' WHERE send_key = 's:2'`)
	its, err := outbox.Unalerted(ctx, d)
	if err != nil || len(its) != 3 || its[2].SendKey != "s:2" || its[2].Report != "complaint" || its[0].Report != "" {
		t.Fatalf("unalerted: %+v, %v", its, err)
	}
	if err := outbox.MarkAlerted(ctx, d, []int64{its[0].ID}, now); err != nil {
		t.Fatal(err)
	}
	if its, _ := outbox.Unalerted(ctx, d); len(its) != 2 || its[0].SendKey != "f:2" {
		t.Errorf("after mark: %+v", its)
	}
}
