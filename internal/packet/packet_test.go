package packet_test

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/packet"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/rotation"
)

func sample() packet.Packet {
	l1 := roster.Position{Format: "morning", Code: "L1", Side: "L", Number: 1, Bread: 1, Wine: 2}
	return packet.Packet{
		AsOf: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC),
		Officers: []officer.Officer{
			{Name: "Elder Able", Office: officer.RE, Email: "elder.able@example.org", Mobile: "+14075550101"},
			{Name: "=HYPERLINK(\"x\")", Office: officer.Deacon, Team: "A", Email: "deacon.baker@example.org"},
		},
		Rosters: []packet.Roster{{Team: "A", ServiceNo: 1, Entries: []roster.Entry{
			{Position: l1, OfficerID: 1, Name: "Elder Able", Home: true},
			{Position: roster.Position{Format: "morning", Code: "W1", Side: "W", Number: 1}},
		}}},
		Lineups: []packet.Lineup{{Name: "Sunday, January 3, 2027, 1st service, 9:30 am", State: "Published", Lead: "Elder Able",
			Rows: []packet.Row{{Code: "L1", Position: "Lakeside 1", Name: "Elder Able", Status: "Confirmed", Trays: "1 bread, 2 wine"},
				{Code: "W1", Position: "Wayside 1", Status: "Open"}}, Standby: []string{"Deacon Baker"}}},
		Rotation: []rotation.Member{{OfficerID: 1, Name: "Elder Able", Place: 1}},
	}
}

func readCSV(t *testing.T, b []byte) [][]string {
	t.Helper()
	rows, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// NFR-13: the packet is a printable document and four spreadsheets.
func TestFiles(t *testing.T) {
	fs, err := packet.Files(sample())
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"packet.html", "officers.csv", "rosters.csv", "lineups.csv", "rotation.csv"}
	if len(fs) != len(names) {
		t.Fatalf("%d files", len(fs))
	}
	by := map[string]packet.File{}
	for i, f := range fs {
		if f.Name != names[i] {
			t.Errorf("file %d is %s, want %s", i, f.Name, names[i])
		}
		by[f.Name] = f
	}

	html := string(by["packet.html"].Data)
	for _, want := range []string{"Communion fallback packet", "elder.able@example.org", "(407) 555-0101", "Team A, 1st service",
		"Elder Able (home position)", "OPEN", "Standby: Deacon Baker", "<li>Elder Able</li>", "@media print",
		"=HYPERLINK(&#34;x&#34;)"} {
		if !strings.Contains(html, want) {
			t.Errorf("packet.html missing %q", want)
		}
	}

	off := readCSV(t, by["officers.csv"].Data)
	if strings.Join(off[0], ",") != "Name,Office,Team,Email,Mobile" || off[1][4] != "(407) 555-0101" || off[1][1] != "Elder (RE)" {
		t.Errorf("officers.csv: %v", off)
	}
	if off[2][0] != `'=HYPERLINK("x")` {
		t.Errorf("formula not guarded: %q", off[2][0])
	}
	ros := readCSV(t, by["rosters.csv"].Data)
	if len(ros) != 3 || ros[1][4] != "Elder Able" || ros[1][5] != "yes" || ros[2][4] != "OPEN" {
		t.Errorf("rosters.csv: %v", ros)
	}
	lin := readCSV(t, by["lineups.csv"].Data)
	if len(lin) != 3 || lin[1][7] != "1 bread, 2 wine" || lin[2][5] != "OPEN" || lin[1][2] != "Elder Able" {
		t.Errorf("lineups.csv: %v", lin)
	}
	rot := readCSV(t, by["rotation.csv"].Data)
	if len(rot) != 2 || rot[1][0] != "1" || rot[1][1] != "Elder Able" {
		t.Errorf("rotation.csv: %v", rot)
	}
}

func TestSafeCell(t *testing.T) {
	for in, want := range map[string]string{
		"=1+1": "'=1+1", "+1": "'+1", "-2": "'-2", "@x": "'@x", "\tx": "'\tx", "Elder Able": "Elder Able", "": "",
		"(407) 555-0101": "(407) 555-0101",
	} {
		if got := packet.SafeCell(in); got != want {
			t.Errorf("SafeCell(%q) = %q, want %q", in, got, want)
		}
	}
}
