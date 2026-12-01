// Package packet renders the fallback packet (NFR-13): what an elder
// needs to run Communion by email if Lineup can't be used. It holds the
// officers with their contact details, both base rosters, the next
// lineups with fill status, and the evening rotation order, as a
// printable HTML document and four spreadsheet files (CSV).
//
// The packet holds contact details (ACC-7), so it is sent only to the
// restricted mailbox holding the packet role, built when it is sent and
// never stored by Lineup. Gathering the data is notice.BuildPacket's job;
// this package only renders it.
package packet

import (
	"bytes"
	"embed"
	"encoding/csv"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/rotation"
)

// Lineups is how many upcoming services the packet shows.
const Lineups = 3

// Packet is everything the packet shows.
type Packet struct {
	AsOf     time.Time // when it was built, Eastern
	Officers []officer.Officer
	Rosters  []Roster
	Lineups  []Lineup
	Rotation []rotation.Member
}

// Roster is one base roster list (OFF-5).
type Roster struct {
	Team      string // "A" or "B"
	ServiceNo int    // 1 or 2
	Entries   []roster.Entry
}

// Name is e.g. "Team A, 1st service".
func (r Roster) Name() string {
	if r.ServiceNo == 1 {
		return "Team " + r.Team + ", 1st service"
	}
	return "Team " + r.Team + ", 2nd service"
}

// Lineup is one upcoming service's lineup.
type Lineup struct {
	Name     string // e.g. "Sunday, January 3, 2027, 1st service, 9:30 am"
	Date     string // YYYY-MM-DD
	State    string // "Draft", "Published" or "Final"
	Lead     string // the day-of lead, or ""
	Evening  bool
	Preacher string // evening only
	Rows     []Row
	Standby  []string
}

// Row is one position.
type Row struct {
	Code, Position, Name, Status, Trays string
}

// File is one rendered file.
type File struct {
	Name, Type string
	Data       []byte
}

// SafeCell stops a spreadsheet reading a cell as a formula: one that
// starts with = + - @ or a tab or return gets a leading apostrophe
// (OFF-10). Mobiles are written as "(407) 555-0101", so they never need it.
func SafeCell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// Files renders the packet: the printable document, then the four
// spreadsheets.
func Files(p Packet) ([]File, error) {
	h, err := HTML(p)
	if err != nil {
		return nil, err
	}
	fs := []File{{"packet.html", "text/html; charset=utf-8", h}}
	for _, c := range []struct {
		name string
		fn   func(Packet) [][]string
	}{
		{"officers.csv", officerRows},
		{"rosters.csv", rosterRows},
		{"lineups.csv", lineupRows},
		{"rotation.csv", rotationRows},
	} {
		b, err := writeCSV(c.fn(p))
		if err != nil {
			return nil, err
		}
		fs = append(fs, File{c.name, "text/csv; charset=utf-8", b})
	}
	return fs, nil
}

func writeCSV(rows [][]string) ([]byte, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	for i, r := range rows {
		if i > 0 { // the header row is ours
			for j := range r {
				r[j] = SafeCell(r[j])
			}
		}
		if err := w.Write(r); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

func officerRows(p Packet) [][]string {
	rows := [][]string{{"Name", "Office", "Team", "Email", "Mobile"}}
	for _, o := range p.Officers {
		rows = append(rows, []string{o.Name, o.Office.Name(), o.Team, o.Email, officer.DisplayMobile(o.Mobile)})
	}
	return rows
}

func rosterRows(p Packet) [][]string {
	rows := [][]string{{"Team", "Service", "Position", "Code", "Officer", "Home position"}}
	for _, r := range p.Rosters {
		for _, e := range r.Entries {
			home := ""
			if e.Home {
				home = "yes"
			}
			rows = append(rows, []string{r.Team, strconv.Itoa(r.ServiceNo), e.Position.Name(), e.Position.Code, vacant(e.Name), home})
		}
	}
	return rows
}

func lineupRows(p Packet) [][]string {
	rows := [][]string{{"Service", "State", "Day-of lead", "Position", "Code", "Officer", "Status", "Trays"}}
	for _, l := range p.Lineups {
		for _, r := range l.Rows {
			rows = append(rows, []string{l.Name, l.State, l.Lead, r.Position, r.Code, vacant(r.Name), r.Status, r.Trays})
		}
	}
	return rows
}

func rotationRows(p Packet) [][]string {
	rows := [][]string{{"Place", "Elder"}}
	for _, m := range p.Rotation {
		rows = append(rows, []string{strconv.Itoa(m.Place), m.Name})
	}
	return rows
}

func vacant(name string) string {
	if name == "" {
		return "OPEN"
	}
	return name
}

//go:embed packet.html
var tmplFS embed.FS

var tmpl = template.Must(template.New("packet.html").Funcs(template.FuncMap{
	"mobile": officer.DisplayMobile,
	"vacant": vacant,
	"when":   func(t time.Time) string { return t.Format("Monday, January 2, 2006, 3:04 pm") },
}).ParseFS(tmplFS, "packet.html"))

// HTML renders the printable document: one self-contained page with its
// own print styles, readable in any browser or mail program.
func HTML(p Packet) ([]byte, error) {
	var b bytes.Buffer
	if err := tmpl.Execute(&b, p); err != nil {
		return nil, fmt.Errorf("packet: %w", err)
	}
	return b.Bytes(), nil
}
