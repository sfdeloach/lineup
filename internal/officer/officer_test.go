package officer_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
)

func TestValidate(t *testing.T) {
	ok := officer.Officer{Name: "Elder Able", Office: officer.RE, Email: "elder.able@example.org"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid RE: %v", err)
	}
	cases := map[string]officer.Officer{
		"blank name":      {Name: " ", Office: officer.RE, Email: "a@example.org"},
		"unknown office":  {Name: "X", Office: "BISHOP", Email: "a@example.org"},
		"RE with team":    {Name: "X", Office: officer.RE, Team: "A", Email: "a@example.org"},
		"TE with team":    {Name: "X", Office: officer.TE, Team: "B", Email: "a@example.org"},
		"deacon no team":  {Name: "X", Office: officer.Deacon, Email: "a@example.org"},
		"deacon bad team": {Name: "X", Office: officer.Deacon, Team: "C", Email: "a@example.org"},
		"bad email":       {Name: "X", Office: officer.RE, Email: "not-an-email"},
		"email with name": {Name: "X", Office: officer.RE, Email: "X <a@example.org>"},
	}
	for name, o := range cases {
		if err := o.Validate(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// OFF-1: officer record holds name, office, team (deacons only), active, email.
func TestCreateGet(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{
		Name: "Deacon Baker", Office: officer.Deacon, Team: "A", Active: true, Email: "deacon.baker@example.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := officer.Get(ctx, d, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != o {
		t.Errorf("got %+v, want %+v", got, o)
	}
	if _, err := officer.Get(ctx, d, 999); !errors.Is(err, officer.ErrNotFound) {
		t.Errorf("missing officer: err = %v, want ErrNotFound", err)
	}

	// Emails are unique, ignoring case.
	_, err = officer.Create(ctx, d, officer.Officer{
		Name: "Deacon Other", Office: officer.Deacon, Team: "B", Active: true, Email: "Deacon.Baker@example.org",
	})
	if err == nil {
		t.Error("duplicate email: want error")
	}
}
