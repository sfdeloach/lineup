package dayof_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/staff"
)

// DAY-1: each service has a day-of lead, a default man changeable
// service by service.
func TestLead(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	jan, err := lineup.GenerateMorning(ctx, d, mustDate(t, "2027-01-03"), lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	feb, err := lineup.GenerateMorning(ctx, d, mustDate(t, "2027-02-07"), lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	services := append(jan, feb...)
	able := byName(t, ctx, d, "Elder Able")
	archer := byName(t, ctx, d, "Elder Archer")
	bishop := byName(t, ctx, d, "Elder Bishop")

	lead := func(serviceID int64) string {
		t.Helper()
		p, err := dayof.Lead(ctx, d, serviceID)
		if errors.Is(err, dayof.ErrNoLead) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return p.Name
	}
	want := func(names ...string) {
		t.Helper()
		for i, s := range services {
			if got := lead(s.ID); got != names[i] {
				t.Errorf("service %s #%d: lead = %q, want %q", s.Date, s.ServiceNo, got, names[i])
			}
		}
	}

	// The seed names a default lead; start from none.
	if _, err := d.ExecContext(ctx, `DELETE FROM day_of_lead_default`); err != nil {
		t.Fatal(err)
	}
	want("", "", "", "")

	// The default applies to every service.
	if err := dayof.SetDefault(ctx, d, able.ID); err != nil {
		t.Fatal(err)
	}
	want("Elder Able", "Elder Able", "Elder Able", "Elder Able")

	// An override changes one service only.
	if err := dayof.SetForService(ctx, d, services[1].ID, archer.ID); err != nil {
		t.Fatal(err)
	}
	want("Elder Able", "Elder Archer", "Elder Able", "Elder Able")

	// Changing the default moves the services without their own lead.
	if err := dayof.SetDefault(ctx, d, bishop.ID); err != nil {
		t.Fatal(err)
	}
	want("Elder Bishop", "Elder Archer", "Elder Bishop", "Elder Bishop")

	// Clearing returns a service to the default.
	if err := dayof.ClearForService(ctx, d, services[1].ID); err != nil {
		t.Fatal(err)
	}
	want("Elder Bishop", "Elder Bishop", "Elder Bishop", "Elder Bishop")

	// A lead deactivated after being set leaves the service without one.
	if err := officer.SetActive(ctx, d, bishop.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := dayof.Lead(ctx, d, services[0].ID); !errors.Is(err, dayof.ErrNoLead) {
		t.Errorf("inactive lead: err = %v, want ErrNoLead", err)
	}
	if _, err := dayof.Lead(ctx, d, 999); !errors.Is(err, dayof.ErrNoService) {
		t.Errorf("missing service: err = %v", err)
	}
	if err := dayof.SetForService(ctx, d, 999, able.ID); !errors.Is(err, dayof.ErrNoService) {
		t.Errorf("set on missing service: err = %v", err)
	}
}

// DAY-1: the lead is an active officer; staff and inactive officers are
// refused.
func TestLeadMustBeActiveOfficer(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	ss, err := lineup.GenerateMorning(ctx, d, mustDate(t, "2027-01-03"), lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	inactive, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Retired", Office: officer.RE,
		Email: "elder.retired@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := staff.Create(ctx, d, staff.Staff{Name: "Staff Shaw", Email: "staff.shaw@example.org", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	// Staff IDs aren't officer IDs; pick one no officer has.
	notOfficer := s.ID + 10000
	for name, id := range map[string]int64{"inactive officer": inactive.ID, "not an officer": notOfficer} {
		if err := dayof.SetDefault(ctx, d, id); err == nil {
			t.Errorf("default %s: want error", name)
		}
		if err := dayof.SetForService(ctx, d, ss[0].ID, id); err == nil {
			t.Errorf("service lead %s: want error", name)
		}
	}
}

func mustDate(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := lineup.ParseDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func byName(t *testing.T, ctx context.Context, q officer.Querier, name string) officer.Officer {
	t.Helper()
	o, err := officer.ByName(ctx, q, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return o
}
