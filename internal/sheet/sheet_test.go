package sheet_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/sheet"
)

const head = "Name,Office,Team,Active,Email,Mobile\n"

func read(t *testing.T, s string) ([]sheet.Row, []sheet.Problem) {
	t.Helper()
	rows, ps, err := sheet.Read(strings.NewReader(s))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return rows, ps
}

func text(ps []sheet.Problem) string {
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.String() + "\n")
	}
	return b.String()
}

// OFF-10: a file as a spreadsheet saves it: BOM, CRLF, columns in
// another order, stray and non-breaking spaces, blank rows, and an
// empty column at the end.
func TestReadTolerant(t *testing.T) {
	rows, ps := read(t, "\ufeffemail, NAME ,mobile,Office,team,\r\n"+
		"elder.able@example.org,  Elder \u00a0 Able ,407.555.0101,re,,\r\n"+
		",,,,,\r\n"+
		"\r\n"+
		"deacon.baker@example.org,Deacon Baker,+1 (407)\u00a0555-0102,Deacon,team b,\r\n"+
		"pastor.allen@example.org,Pastor Allen,,Pastor (TE)\r\n")
	if len(ps) > 0 {
		t.Fatalf("problems:\n%s", text(ps))
	}
	want := []sheet.Row{
		{2, officer.Officer{Name: "Elder Able", Office: officer.RE, Active: true, Email: "elder.able@example.org", Mobile: "+14075550101"}},
		{5, officer.Officer{Name: "Deacon Baker", Office: officer.Deacon, Team: "B", Active: true, Email: "deacon.baker@example.org", Mobile: "+14075550102"}},
		{6, officer.Officer{Name: "Pastor Allen", Office: officer.TE, Active: true, Email: "pastor.allen@example.org"}},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %+v", rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d\n got %+v\nwant %+v", i, rows[i], want[i])
		}
	}
}

func TestReadActive(t *testing.T) {
	for in, want := range map[string]bool{"": true, "yes": true, "Y": true, "TRUE": true, "no": false, "n": false, "False": false} {
		rows, ps := read(t, head+"Elder Able,RE,,"+in+",elder.able@example.org,\n")
		if len(ps) > 0 || rows[0].Officer.Active != want {
			t.Errorf("%q: %+v %s", in, rows, text(ps))
		}
	}
}

// Every problem is found in one pass, by line and column, and nothing
// from a cell is repeated (ACC-7).
func TestReadProblems(t *testing.T) {
	_, ps := read(t, head+
		"Zebedee One,Elder,,yes,zebedee.one@example.org,\n"+ // 2: which kind?
		"Zebedee Two,Deacon,C,yes,zebedee.two@example.org,\n"+ // 3: no such team
		"Zebedee Three,RE,A,maybe,zebedee.three@example.org,4.07E+09\n"+ // 4: three problems
		"zebedee one,RE,,yes,ZEBEDEE.TWO@example.org,555-0199\n"+ // 5: name, address, short number
		"Zebedee Six,RE,,no,,\n"+ // 6: no address
		",TE,,yes,zebedee@nodot,\n"+ // 7: no name, bad address
		"Zebedee Eight,TE,,yes,zebedee.eight@example.org,,surprise\n"+ // 8: extra cell
		"Zebedee Nine,,,yes,zebedee.nine@example.org,\n") // 9: no office
	got := text(ps)
	for _, want := range []string{
		"line 2, Office: Enter TE, RE or Deacon.",
		"line 3, Team: Choose Team A or Team B.",
		"line 4, Team: Only deacons have a team.",
		"line 4, Active: Enter yes or no",
		"line 4, Mobile: The spreadsheet shortened this number.",
		"line 5, Name: The same name is on line 2.",
		"line 5, Email: The same address is on line 3.",
		"line 5, Mobile: Enter a 10-digit number",
		"line 6, Email: Every officer needs an email address",
		"line 7, Name: Enter his name.",
		"line 7, Email: Enter an email address",
		"line 8: There is something in a column with no heading.",
		"line 9, Office: Enter TE, RE or Deacon.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if len(ps) != 13 {
		t.Errorf("%d problems, want 13", len(ps))
	}
	for _, secret := range []string{"ebedee", "surprise", "maybe", "4.07", "0199", "nodot"} {
		if strings.Contains(got, secret) {
			t.Errorf("repeats a cell: %q", secret)
		}
	}
	if t.Failed() {
		t.Log("\n" + got)
	}
}

func TestReadHeader(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     []string
	}{
		{"no header row", "Zebedee One,RE,,yes,zebedee@example.org,\n", []string{"Column 1 has a heading", "Column 5 has a heading", "Name: This column is missing"}},
		{"unknown", "Name,Office,Email,Zebedee\n", []string{"line 1: Column 4 has a heading"}},
		{"twice", "Name,Office,Email,name\n", []string{"line 1, Name: This column is there twice"}},
		{"missing", "Name,Team\n", []string{"Office: This column is missing", "Email: This column is missing"}},
		{"semicolons", "Name;Office;Email\nZebedee;RE;z@example.org\n", []string{"separated by commas"}},
	} {
		rows, ps := read(t, c.in)
		got := text(ps)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in\n%s", c.name, w, got)
			}
		}
		if rows != nil || strings.Contains(got, "ebedee") {
			t.Errorf("%s: rows %v or a cell repeated:\n%s", c.name, rows, got)
		}
	}
}

func TestReadRefused(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     error
	}{
		{"empty", "", sheet.ErrEmpty},
		{"header only", head, sheet.ErrEmpty},
		{"Windows-1252", head + "Elder Andr\xe9,RE,,yes,a@example.org,\n", sheet.ErrEncoding},
		{"UTF-16", "\xff\xfeN\x00a\x00", sheet.ErrEncoding},
		{"too big", head + strings.Repeat(" ", 1<<20), sheet.ErrTooBig},
	} {
		if _, _, err := sheet.Read(strings.NewReader(c.in)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	_, _, err := sheet.Read(strings.NewReader(head + "Zebedee \"One,RE\n"))
	if err == nil || strings.Contains(err.Error(), "ebedee") || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("bad quotes: %v", err)
	}
	if rows, ps := read(t, strings.ReplaceAll(head+"Elder Able,RE,,yes,elder.able@example.org,\n", "\n", "\r")); len(rows) != 1 || len(ps) > 0 {
		t.Errorf("old Mac line ends: %v %s", rows, text(ps))
	}
}

// OFF-10: what is written reads back the same, formula guards included.
func TestRoundTrip(t *testing.T) {
	os := []officer.Officer{
		{Name: `=HYPERLINK("x")`, Office: officer.RE, Active: true, Email: "elder.odd@example.org"},
		{Name: "Deacon O'Baker", Office: officer.Deacon, Team: "A", Active: true, Email: "+deacon@example.org", Mobile: "+14075550102"},
		{Name: "Pastor Allen, Jr.", Office: officer.TE, Active: false, Email: "pastor.allen@example.org"},
	}
	var b bytes.Buffer
	if err := sheet.Write(&b, os); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `'=HYPERLINK`) || !strings.Contains(b.String(), "'+deacon@") {
		t.Errorf("not guarded:\n%s", b.String())
	}
	rows, ps := read(t, b.String())
	if len(ps) > 0 || len(rows) != len(os) {
		t.Fatalf("%d rows; %s", len(rows), text(ps))
	}
	for i := range os {
		if rows[i].Officer != os[i] {
			t.Errorf("got %+v\nwant %+v", rows[i].Officer, os[i])
		}
	}
}
