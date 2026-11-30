package audit_test

import (
	"context"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/dbtest"
)

// ACC-8: entries record who, on whose behalf, when and what, and come
// back newest first.
func TestRecordList(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	t0 := time.Date(2027, 1, 5, 15, 0, 0, 0, time.UTC)
	for i, e := range []audit.Entry{
		{At: t0, Actor: "admin-ui", Kind: audit.Officer, SubjectID: 3, Subject: "Deacon Baker", Action: "create"},
		{At: t0.Add(time.Hour), Actor: "staff:1", OnBehalfOf: "officer:3", Kind: audit.Role, SubjectID: 2,
			Subject: "Assistant Ford", Action: "grant viewer"},
	} {
		if err := audit.Record(ctx, d, e); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
	}
	es, err := audit.List(ctx, d, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 || es[0].Action != "grant viewer" || es[0].OnBehalfOf != "officer:3" ||
		!es[0].At.Equal(t0.Add(time.Hour)) || es[1].SubjectID != 3 || es[1].OnBehalfOf != "" {
		t.Errorf("List = %+v", es)
	}
	if err := audit.Record(ctx, d, audit.Entry{Kind: audit.Officer, Action: "create"}); err == nil {
		t.Error("an entry with no actor was recorded")
	}
	if err := audit.Record(ctx, d, audit.Entry{Actor: "cli", Kind: "lineup", Action: "x"}); err == nil {
		t.Error("an entry of an unknown kind was recorded")
	}
}

// ACC-8: entries older than the retention go; the boundary stays.
func TestPrune(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	now := time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{
		now.AddDate(-1, 0, -1), // 12 months and a day: goes
		now.AddDate(-1, 0, 0),  // exactly 12 months: stays
		now.AddDate(0, -3, 0),  // stays
	} {
		if err := audit.Record(ctx, d, audit.Entry{At: at, Actor: "cli", Kind: audit.Setting, Subject: "k", Action: "set"}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := audit.Prune(ctx, d, 12, now)
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1", n, err)
	}
	if es, _ := audit.List(ctx, d, 10); len(es) != 2 {
		t.Errorf("%d entries left, want 2", len(es))
	}
	if _, err := audit.Prune(ctx, d, 0, now); err == nil {
		t.Error("Prune with 0 months succeeded")
	}
}

// ACC-8, ACC-7: Diff names changed fields and never shows contact values.
func TestDiff(t *testing.T) {
	got := audit.Diff(
		audit.Field{Name: "name", Old: "Deacon Baker", New: "Deacon Barker"},
		audit.Field{Name: "office", Old: "RE", New: "RE"},
		audit.Field{Name: "team", Old: "", New: "A"},
		audit.Field{Name: "email", Old: "baker@example.org", New: "barker@example.org", Contact: true},
		audit.Field{Name: "mobile", Old: "", New: "+14075550123", Contact: true},
	)
	want := "name: Deacon Baker → Deacon Barker; team: (none) → A; email changed; mobile added"
	if got != want {
		t.Errorf("Diff = %q\nwant  %q", got, want)
	}
	if got := audit.Diff(audit.Field{Name: "mobile", Old: "+14075550123", Contact: true}); got != "mobile removed" {
		t.Errorf("removed mobile: %q", got)
	}
	if got := audit.Diff(audit.Field{Name: "name", Old: "A", New: "A"}); got != "" {
		t.Errorf("no change: %q", got)
	}
}
