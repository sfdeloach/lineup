package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/sheet"
)

func writeFile(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "list.csv")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func export(t *testing.T, dbPath string) string {
	t.Helper()
	d, err := db.OpenMigrated(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	os, err := officer.List(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := sheet.Write(&b, os); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// OFF-10: check, fix, load once, export and load again elsewhere. What
// is printed never holds a name, an address or a number.
func TestCLIOfficers(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	const good = "Name,Office,Team,Active,Email,Mobile\n" +
		"Zebedee Elder,RE,,yes,zebedee.elder@example.org,407-555-0101\n" +
		"Zebedee Pastor,TE,,yes,zebedee.pastor@example.org,\n" +
		"Zebedee Deacon,Deacon,A,yes,zebedee.deacon@example.org,(407) 555-0102\n" +
		"Zebedee Former,Deacon,B,no,zebedee.former@example.org,\n"
	quiet := func(out string) {
		t.Helper()
		for _, s := range []string{"ebedee", "@", "0101", "0102"} {
			if strings.Contains(out, s) {
				t.Errorf("printed %q:\n%s", s, out)
			}
		}
	}

	bad := writeFile(t, strings.Replace(good, "407-555-0101", "555-0101", 1)+"Zebedee Elder,RE,,yes,other@example.org,\n")
	for _, sub := range []string{"check", "import"} {
		code, out := cli(t, "officers", sub, "-db", dbPath, bad)
		if code != 1 || !strings.Contains(out, "line 2, Mobile:") || !strings.Contains(out, "line 6, Name: The same name is on line 2") ||
			!strings.Contains(out, "2 to fix; nothing was loaded") {
			t.Errorf("%s: %d %s", sub, code, out)
		}
		quiet(out)
	}
	if export(t, dbPath) != "Name,Office,Team,Active,Email,Mobile\n" {
		t.Fatal("a bad file loaded someone")
	}

	file := writeFile(t, good)
	const counts = "Officers: 4. Pastors (TE): 1. Elders (RE): 1. Deacons: 1 on Team A, 1 on Team B. Inactive: 1."
	code, out := cli(t, "officers", "check", "-db", dbPath, file)
	if code != 0 || !strings.Contains(out, counts) || !strings.Contains(out, "Nothing was loaded") {
		t.Fatalf("check: %d %s", code, out)
	}
	quiet(out)
	if code, out = cli(t, "officers", "-db", dbPath, "import", file); code != 0 || !strings.Contains(out, counts) || !strings.Contains(out, "delete the file") {
		t.Fatalf("import: %d %s", code, out)
	}
	quiet(out)
	if code, out = cli(t, "officers", "import", "-db", dbPath, file); code != 1 || !strings.Contains(out, "loaded only once") {
		t.Errorf("again: %d %s", code, out)
	}

	first := export(t, dbPath)
	other := filepath.Join(t.TempDir(), "other.db")
	if code, out := cli(t, "officers", "import", "-db", other, writeFile(t, first)); code != 0 {
		t.Fatalf("export back in: %s", out)
	}
	if second := export(t, other); second != first {
		t.Errorf("round trip\n got %s\nwant %s", second, first)
	}

	if code, out := cli(t, "officers", "-db", dbPath); code != 1 || !strings.Contains(out, "want: check FILE") {
		t.Errorf("no args: %d %s", code, out)
	}
	if code, _ := cli(t, "officers", "check", "-db", dbPath, filepath.Join(t.TempDir(), "none.csv")); code != 1 {
		t.Error("missing file accepted")
	}
}

// ACC-3: the first administrator, from an officer or a new staff member.
func TestCLIAdmin(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	file := writeFile(t, "Name,Office,Active,Email\nElder Able,RE,yes,elder.able@example.org\nElder Gone,RE,no,elder.gone@example.org\n")
	if code, out := cli(t, "officers", "import", "-db", dbPath, file); code != 0 {
		t.Fatal(out)
	}
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 1, "want: EMAIL"},
		{[]string{"nobody@example.org"}, 1, "nobody in Lineup has that address"},
		{[]string{"elder.gone@example.org"}, 1, "inactive"},
		{[]string{"-name", "Admin Avery", "elder.able@example.org"}, 1, "leave out -name"},
		{[]string{"-name", "Admin Avery", "admin.avery@example"}, 1, "Enter an email address"},
		{[]string{"ELDER.ABLE@example.org"}, 0, "Elder Able is now an administrator"},
		{[]string{"elder.able@example.org"}, 0, "already an administrator"},
		{[]string{"-name", "Admin Avery", "admin.avery@example.org"}, 0, "Admin Avery is now an administrator"},
	} {
		if code, out := cli(t, append([]string{"admin", "-db", dbPath}, c.args...)...); code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%q: %d %s", c.args, code, out)
		}
	}
	_, out := cli(t, "audit", "-db", dbPath)
	if strings.Count(out, "grant admin") != 2 || strings.Contains(out, "@") {
		t.Errorf("audit:\n%s", out)
	}
}
