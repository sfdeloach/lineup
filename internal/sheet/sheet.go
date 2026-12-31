// Package sheet writes the officer list to a spreadsheet and reads one
// back (OFF-10). Both use the same CSV columns, so an exported list can
// be loaded into a new database.
//
// Problems with a file are reported by line and column only, and never
// repeat what a cell holds: a real file is full of contact details
// (ACC-7, NFR-14).
package sheet

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/packet"
)

// Header is the first row of the officer spreadsheet.
var Header = []string{"Name", "Office", "Team", "Active", "Email", "Mobile"}

// required are the columns a file can't be loaded without.
var required = []string{"Name", "Office", "Email"}

// maxSize is far more than any officer list needs.
const maxSize = 1 << 20

// Write writes officers as CSV, guarding each cell against being read
// as a formula.
func Write(w io.Writer, os []officer.Officer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(Header); err != nil {
		return err
	}
	for _, o := range os {
		active := "yes"
		if !o.Active {
			active = "no"
		}
		row := []string{o.Name, string(o.Office), o.Team, active, o.Email, officer.DisplayMobile(o.Mobile)}
		for i := range row {
			row[i] = packet.SafeCell(row[i])
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Row is one officer read from a file, not yet stored.
type Row struct {
	Line    int
	Officer officer.Officer
}

// Problem is something to fix in the file. Column is empty when the
// problem is with the whole line.
type Problem struct {
	Line    int
	Column  string
	Message string
}

func (p Problem) String() string {
	if p.Column == "" {
		return fmt.Sprintf("line %d: %s", p.Line, p.Message)
	}
	return fmt.Sprintf("line %d, %s: %s", p.Line, p.Column, p.Message)
}

// Errors for a file that can't be read at all.
var (
	ErrTooBig   = errors.New("the file is over 1 MB, too big to be an officer list")
	ErrEncoding = errors.New(`the file isn't UTF-8 text: in the spreadsheet, save it as "CSV UTF-8"`)
	ErrEmpty    = errors.New("the file has no officers in it")
)

// Read reads officers from a CSV file laid out as Write does. Columns
// may be in any order; Team, Active and Mobile may be left out. It
// returns every problem it finds, not just the first; the rows are fit
// to load only when there are none.
func Read(r io.Reader) ([]Row, []Problem, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxSize+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > maxSize {
		return nil, nil, ErrTooBig
	}
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return nil, nil, ErrEncoding
	}
	if !bytes.Contains(b, []byte("\n")) { // an old Mac file
		b = bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
	}
	cr := csv.NewReader(bytes.NewReader(b))
	cr.FieldsPerRecord = -1

	var cols []string // the column each cell belongs to; "" for no heading
	var rows []Row
	var ps []Problem
	names, emails := map[string]int{}, map[string]int{}
	for {
		cells, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err // a *csv.ParseError: positions, never contents
		}
		line, _ := cr.FieldPos(0)
		for i, c := range cells {
			cells[i] = clean(c)
		}
		if strings.Join(cells, "") == "" {
			continue
		}
		if cols == nil {
			if cols, ps = header(line, cells); len(ps) > 0 {
				return nil, ps, nil
			}
			continue
		}
		o, p, extra := parse(cols, cells)
		if extra {
			ps = append(ps, Problem{line, "", "There is something in a column with no heading."})
		}
		if n := names[strings.ToLower(o.Name)]; n > 0 && o.Name != "" {
			p.Add("name", fmt.Sprintf("The same name is on line %d. Lineups show names only, so tell the two apart.", n))
		} else {
			names[strings.ToLower(o.Name)] = line
		}
		if n := emails[strings.ToLower(o.Email)]; n > 0 && o.Email != "" {
			p.Add("email", fmt.Sprintf("The same address is on line %d. Each person needs his own.", n))
		} else {
			emails[strings.ToLower(o.Email)] = line
		}
		ps = append(ps, Problems(line, p)...)
		rows = append(rows, Row{line, o})
	}
	if len(rows) == 0 {
		return nil, nil, ErrEmpty
	}
	return rows, ps, nil
}

// Problems turns field problems into a line's problems, in column order.
func Problems(line int, p check.Problems) []Problem {
	var out []Problem
	for _, h := range Header {
		if msg, ok := p[strings.ToLower(h)]; ok {
			out = append(out, Problem{line, h, msg})
		}
	}
	return out
}

// clean trims a cell, collapses the spaces in it (non-breaking ones
// too), and removes the apostrophe Write puts before a formula.
func clean(v string) string {
	if g, ok := strings.CutPrefix(strings.TrimSpace(v), "'"); ok && packet.SafeCell(g) != g {
		v = g
	}
	return strings.Join(strings.Fields(v), " ")
}

// header matches the first row to the known columns. A heading it
// doesn't know is named by position only: in a file with no header row,
// it is someone's details.
func header(line int, cells []string) ([]string, []Problem) {
	if len(cells) == 1 && strings.ContainsAny(cells[0], ";\t|") {
		return nil, []Problem{{line, "", "The columns must be separated by commas."}}
	}
	var ps []Problem
	cols := make([]string, len(cells))
	for i, c := range cells {
		if c == "" {
			continue
		}
		k := slices.IndexFunc(Header, func(h string) bool { return strings.EqualFold(h, c) })
		switch {
		case k < 0:
			ps = append(ps, Problem{line, "", fmt.Sprintf("Column %d has a heading Lineup doesn't know. The first row must hold the headings, from: %s.",
				i+1, strings.Join(Header, ", "))})
		case slices.Contains(cols, Header[k]):
			ps = append(ps, Problem{line, Header[k], "This column is there twice."})
		default:
			cols[i] = Header[k]
		}
	}
	for _, h := range required {
		if !slices.Contains(cols, h) {
			ps = append(ps, Problem{line, h, "This column is missing."})
		}
	}
	return cols, ps
}

// scientific is what a spreadsheet makes of a long number, such as
// 4.07E+09: the digits are gone.
var scientific = regexp.MustCompile(`(?i)^\d(\.\d+)?E\+?\d+$`)

// parse reads one officer. extra reports a cell under no heading.
func parse(cols, cells []string) (o officer.Officer, p check.Problems, extra bool) {
	p = check.Problems{}
	o.Active = true
	for i, v := range cells {
		if v == "" {
			continue
		}
		col := ""
		if i < len(cols) {
			col = cols[i]
		}
		switch col {
		case "Name":
			o.Name = v
		case "Office":
			o.Office = office(v)
		case "Team":
			o.Team = team(v)
		case "Active":
			switch strings.ToLower(v) {
			case "yes", "y", "true":
			case "no", "n", "false":
				o.Active = false
			default:
				p.Add("active", "Enter yes or no, or leave it blank for yes.")
			}
		case "Email":
			o.Email = v
		case "Mobile":
			if m, err := officer.NormalizeMobile(v); err == nil {
				o.Mobile = m
			} else {
				o.Mobile = v // Check reports it
				if scientific.MatchString(v) {
					p.Add("mobile", "The spreadsheet shortened this number. Format the column as text and enter the number again.")
				}
			}
		default:
			extra = true
		}
	}
	if o.Office == "" {
		p.Add("office", "Enter TE, RE or Deacon.")
	}
	if o.Email == "" {
		p.Add("email", "Every officer needs an email address to be loaded, inactive ones too.")
	}
	for field, msg := range o.Check() {
		p.Add(field, msg)
	}
	return o, p, extra
}

// office reads an office as a code or as Lineup shows it. "Elder" alone
// could be either kind, so it isn't accepted.
func office(v string) officer.Office {
	for _, o := range []officer.Office{officer.TE, officer.RE, officer.Deacon} {
		if strings.EqualFold(v, string(o)) || strings.EqualFold(v, o.Name()) {
			return o
		}
	}
	return ""
}

// team reads "A" or "Team A". Anything else is returned as it is, for
// Check to refuse.
func team(v string) string {
	t := strings.ToUpper(v)
	return strings.TrimPrefix(t, "TEAM ")
}
