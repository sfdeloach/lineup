package person_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

func TestRefString(t *testing.T) {
	for _, r := range []person.Ref{person.OfficerRef(3), person.StaffRef(12)} {
		got, err := person.ParseRef(r.String())
		if err != nil || got != r {
			t.Errorf("ParseRef(%q) = %v, %v", r.String(), got, err)
		}
	}
	if s := person.OfficerRef(3).String(); s != "officer:3" {
		t.Errorf("String = %q, want officer:3", s)
	}
	for _, s := range []string{"", "officer", "officer:", "officer:0", "officer:-1", "officer:03",
		"admin:1", "system", "staff:1x", " staff:1"} {
		if _, err := person.ParseRef(s); !errors.Is(err, person.ErrBadRef) {
			t.Errorf("ParseRef(%q): err = %v, want ErrBadRef", s, err)
		}
	}
}

func TestLookup(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Able", Office: officer.RE, Active: true,
		Email: "elder.able@example.org", Mobile: "407 555 0100"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Assistant Quinn", Active: false, Email: "assistant.quinn@example.org"})
	if err != nil {
		t.Fatal(err)
	}

	got, err := person.Lookup(ctx, d, person.OfficerRef(o.ID))
	want := person.Person{Ref: person.OfficerRef(o.ID), Name: "Elder Able", Email: "elder.able@example.org",
		Mobile: "+14075550100", Active: true}
	if err != nil || got != want {
		t.Errorf("officer: got %+v, %v; want %+v", got, err, want)
	}
	got, err = person.Lookup(ctx, d, person.StaffRef(s.ID))
	want = person.Person{Ref: person.StaffRef(s.ID), Name: "Assistant Quinn", Email: "assistant.quinn@example.org"}
	if err != nil || got != want {
		t.Errorf("staff: got %+v, %v; want %+v", got, err, want)
	}
	for _, r := range []person.Ref{person.OfficerRef(999), person.StaffRef(999)} {
		if _, err := person.Lookup(ctx, d, r); !errors.Is(err, person.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", r, err)
		}
	}
	if _, err := person.Lookup(ctx, d, person.Ref{Kind: "admin", ID: 1}); !errors.Is(err, person.ErrBadRef) {
		t.Errorf("bad kind: err = %v", err)
	}
}

// CRC-1: the actor strings already recorded on assignment events keep
// their form.
func TestActorFormUnchanged(t *testing.T) {
	if got := person.OfficerRef(7).String(); got != "officer:7" {
		t.Errorf("officer actor = %q", got)
	}
	if got := person.StaffRef(2).String(); got != "staff:2" {
		t.Errorf("staff actor = %q", got)
	}
}
