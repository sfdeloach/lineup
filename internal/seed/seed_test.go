package seed_test

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/seed"
)

const seedPath = "../../testdata/seed.json"

func TestLoadRepoSeed(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	f, err := os.Open(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := seed.Load(ctx, d, f); err != nil {
		t.Fatal(err)
	}

	offs, err := officer.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	count := map[officer.Office]int{}
	for _, o := range offs {
		count[o.Office]++
	}
	if count[officer.TE] != 4 || count[officer.RE] != 13 {
		t.Errorf("got %d TEs and %d REs, want 4 and 13", count[officer.TE], count[officer.RE])
	}

	es, err := roster.List(ctx, d, "A", 2)
	if err != nil {
		t.Fatal(err)
	}
	var vacant []string
	for _, e := range es {
		if e.OfficerID == 0 {
			vacant = append(vacant, e.Position.Code)
		}
	}
	if strings.Join(vacant, ",") != "W10" {
		t.Errorf("team A service 2 vacant = %v, want [W10]", vacant)
	}
}

// NFR-14: the repository seed uses invented officers and example.org
// addresses only.
func TestRepoSeedIsInvented(t *testing.T) {
	b, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`).FindAllString(string(b), -1) {
		if !strings.HasSuffix(m, "@example.org") {
			t.Errorf("seed contains a non-example address: %s", m)
		}
	}
	name := regexp.MustCompile(`"name":\s*"([^"]+)"`)
	for _, m := range name.FindAllStringSubmatch(string(b), -1) {
		if !regexp.MustCompile(`^(Pastor|Elder|Deacon) [A-Z][a-z]+$`).MatchString(m[1]) {
			t.Errorf("seed name %q is not in the invented 'Title Surname' form", m[1])
		}
	}
}

func TestLoadRefusesNonEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	in := `{"officers":[{"name":"Elder Able","office":"RE","email":"elder.able@example.org"}]}`
	if err := seed.Load(ctx, d, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	if err := seed.Load(ctx, d, strings.NewReader(in)); !errors.Is(err, seed.ErrNotEmpty) {
		t.Errorf("second load: err = %v, want ErrNotEmpty", err)
	}
}

// A bad seed leaves the database unchanged.
func TestLoadIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	in := `{
	  "officers": [
	    {"name":"Elder Able","office":"RE","email":"elder.able@example.org"},
	    {"name":"Pastor Allen","office":"TE","email":"pastor.allen@example.org"}
	  ],
	  "homes": {"Elder Able":"L1", "Pastor Allen":"L2"}
	}`
	if err := seed.Load(ctx, d, strings.NewReader(in)); err == nil {
		t.Fatal("TE home position: want error (OFF-4)")
	}
	offs, _ := officer.List(ctx, d)
	if len(offs) != 0 {
		t.Errorf("after failed load: %d officers, want 0", len(offs))
	}
}

func TestLoadRejectsUnknownNamesAndFields(t *testing.T) {
	ctx := context.Background()
	for name, in := range map[string]string{
		"unknown officer": `{"officers":[],"homes":{"Elder Nobody":"L1"}}`,
		"unknown field":   `{"officers":[],"phone":"x"}`,
		"duplicate name": `{"officers":[
			{"name":"Elder Able","office":"RE","email":"a@example.org"},
			{"name":"Elder Able","office":"RE","email":"b@example.org"}]}`,
	} {
		if err := seed.Load(ctx, dbtest.New(t), strings.NewReader(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
