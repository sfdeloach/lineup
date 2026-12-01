package guide

import (
	"strings"
	"unicode"
)

// Block kinds.
const (
	Paragraph = "p"
	Steps     = "ol" // lines starting "1.", "2." …
	Bullets   = "ul" // lines starting "- "
)

// Block is one paragraph or list of a guide's text. It holds plain
// strings only, so the page template escapes everything: a guide can
// never carry markup or script, whatever is typed.
type Block struct {
	Kind  string
	Text  string   // a paragraph
	Items []string // a list's items
}

// Render turns a part's text into blocks. The format is small on
// purpose, so it reads the same as plain text in an email or on paper:
//
//   - a blank line separates paragraphs;
//   - lines starting with a number and a full stop ("1. ") are steps;
//   - lines starting with "- " are bullets;
//   - other lines next to each other join into one paragraph.
func Render(body string) []Block {
	var out []Block
	var para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, Block{Kind: Paragraph, Text: strings.Join(para, " ")})
			para = nil
		}
	}
	item := func(kind, text string) {
		flush()
		if n := len(out); n > 0 && out[n-1].Kind == kind {
			out[n-1].Items = append(out[n-1].Items, text)
			return
		}
		out = append(out, Block{Kind: kind, Items: []string{text}})
	}
	last := "" // the kind of the line before, so a blank line ends a list
	for line := range strings.SplitSeq(Normalize(body), "\n") {
		l := strings.TrimSpace(line)
		switch {
		case l == "":
			flush()
			last = ""
		case strings.HasPrefix(l, "- "):
			if last != Bullets {
				flush()
				out = append(out, Block{Kind: Bullets})
			}
			item(Bullets, strings.TrimSpace(l[2:]))
			last = Bullets
		case isStep(l):
			if last != Steps {
				flush()
				out = append(out, Block{Kind: Steps})
			}
			_, text, _ := strings.Cut(l, ".")
			item(Steps, strings.TrimSpace(text))
			last = Steps
		default:
			para = append(para, l)
			last = Paragraph
		}
	}
	flush()
	return out
}

// isStep reports whether a line starts with a number, a full stop and a
// space, like "3. Serve your sections".
func isStep(l string) bool {
	i := 0
	for i < len(l) && i < 3 && unicode.IsDigit(rune(l[i])) {
		i++
	}
	return i > 0 && len(l) > i+1 && l[i] == '.' && l[i+1] == ' '
}
