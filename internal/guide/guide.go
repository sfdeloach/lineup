// Package guide holds the written position guides (GEN-9). A guide is a
// shared part, the same for a group of positions, followed by the
// position's own part:
//
//   - morning 1–9 share the serving sequence of the stack (SPEC §1.3);
//   - morning 10, the cry room position, has its own shared part;
//   - the six evening positions share the evening part (SPEC §1.4);
//   - standing by has a guide of its own, with no position part.
//
// Guides are written by position, never by name, and anyone with a
// guide's link may read it. Lineup ships invented default text for every
// part; the administrator's edits are stored in the guides table and an
// edited part can be reset to its default.
package guide

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/roster"
)

// Shared parts' keys. Position parts are keyed by position code.
const (
	Stack   = "morning-stack" // morning positions 1–9: the stack's sequence
	Ten     = "morning-10"    // morning position 10: the cry room position
	Evening = "evening"       // the six evening positions
	Standby = "standby"       // standing by (STB-1); the whole guide
)

// Shared lists the shared parts in display order.
var Shared = []string{Stack, Ten, Evening, Standby}

var sharedTitles = map[string]string{
	Stack:   "Morning, positions 1 to 9 (the stack)",
	Ten:     "Morning, position 10 (cry rooms)",
	Evening: "Evening service",
	Standby: "Standing by",
}

// MaxLen is the longest a part may be, in characters.
const MaxLen = 8000

const stamp = "2006-01-02T15:04:05Z"

//go:embed defaults/*.txt
var defaultFS embed.FS

// ErrNoPart is returned for a key that isn't a guide part.
var ErrNoPart = errors.New("guide: no such part")

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Part is one editable piece of guide text.
type Part struct {
	Key       string
	Title     string // e.g. "Lakeside 3" or "Evening service"
	Body      string // the text in use: the administrator's, or the default
	Default   string // the invented text Lineup ships
	Edited    bool   // the administrator's text is in use
	UpdatedAt time.Time
	UpdatedBy string
}

// Blocks is the part's text ready to show (see Render).
func (p Part) Blocks() []Block { return Render(p.Body) }

// Guide is what a guide page shows: the position (nil for standby), its
// shared part, and its own part (empty for standby).
type Guide struct {
	Position *roster.Position
	Shared   Part
	Own      *Part
}

// SharedFor is the shared part's key for a position.
func SharedFor(p roster.Position) string {
	switch {
	case p.Format == "evening":
		return Evening
	case p.Number == 10:
		return Ten
	default:
		return Stack
	}
}

// part works out a part's title and default text. Position parts' defaults
// are written from the position's data, by position, never by name.
func part(ctx context.Context, q Querier, key string) (Part, error) {
	if t, ok := sharedTitles[key]; ok {
		b, err := defaultFS.ReadFile("defaults/" + key + ".txt")
		if err != nil {
			return Part{}, err
		}
		return Part{Key: key, Title: t, Default: strings.TrimSpace(string(b))}, nil
	}
	p, err := roster.PositionByCode(ctx, q, key)
	if err != nil {
		return Part{}, fmt.Errorf("%w: %q", ErrNoPart, key)
	}
	return Part{Key: key, Title: p.Name(), Default: positionDefault(p)}, nil
}

func positionDefault(p roster.Position) string {
	side := p.SideName()
	switch {
	case p.Format == "evening" && p.Spot == "transept" && p.Side == "L":
		return "As Lakeside transept you also serve the pastor in the pulpit.\n\n" +
			"The sections this position serves are still to be written."
	case p.Format == "evening" && p.Spot == "transept":
		return "As Wayside transept you also serve the organist.\n\n" +
			"The sections this position serves are still to be written."
	case p.Format == "evening":
		return fmt.Sprintf("You serve the %s %s sections.\n\nThe exact rows are still to be written.", side, p.Spot)
	case p.Number == 10 && p.Side == "L":
		return "Your areas on Lakeside:\n\n" +
			"- the Lakeside cry room\n" +
			"- the audio and sound booths\n" +
			"- the seating along the Lakeside wall aisle"
	case p.Number == 10:
		return "Your areas on Wayside:\n\n" +
			"- the Wayside cry room\n" +
			"- the seating along the Wayside wall aisle"
	default:
		return fmt.Sprintf("You serve the %s sections marked %d on the seating plan.\n\n"+
			"The exact rows are still to be written.", side, p.Number)
	}
}

// Get returns a part with the text in use.
func Get(ctx context.Context, q Querier, key string) (Part, error) {
	p, err := part(ctx, q, key)
	if err != nil {
		return p, err
	}
	var at string
	err = q.QueryRowContext(ctx, `SELECT body, updated_at, updated_by FROM guides WHERE key = ?`, key).
		Scan(&p.Body, &at, &p.UpdatedBy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		p.Body = p.Default
		return p, nil
	case err != nil:
		return p, err
	}
	p.Edited = true
	p.UpdatedAt, _ = time.Parse(stamp, at)
	return p, nil
}

// List returns every part: the shared ones, then each position's in
// display order (morning, then evening).
func List(ctx context.Context, q Querier) ([]Part, error) {
	keys := append([]string(nil), Shared...)
	for _, f := range []string{"morning", "evening"} {
		ps, err := roster.Positions(ctx, q, f)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			keys = append(keys, p.Code)
		}
	}
	out := make([]Part, 0, len(keys))
	for _, k := range keys {
		p, err := Get(ctx, q, k)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// For returns the guide for a position code, or the standby guide for
// Standby.
func For(ctx context.Context, q Querier, code string) (Guide, error) {
	if code == Standby {
		s, err := Get(ctx, q, Standby)
		return Guide{Shared: s}, err
	}
	pos, err := roster.PositionByCode(ctx, q, code)
	if err != nil {
		return Guide{}, fmt.Errorf("%w: %q", ErrNoPart, code)
	}
	s, err := Get(ctx, q, SharedFor(pos))
	if err != nil {
		return Guide{}, err
	}
	own, err := Get(ctx, q, code)
	if err != nil {
		return Guide{}, err
	}
	return Guide{Position: &pos, Shared: s, Own: &own}, nil
}

// Normalize tidies text as typed: Windows line ends become plain ones,
// trailing spaces go, and the whole is trimmed.
func Normalize(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// Check returns what's wrong with a part's text, under the field "body".
func Check(body string) check.Problems {
	p := check.Problems{}
	switch n := utf8.RuneCountInString(Normalize(body)); {
	case n == 0:
		p.Add("body", "Enter the guide text. An edited part can go back to Lineup's text with its Reset button.")
	case n > MaxLen:
		p.Add("body", fmt.Sprintf("Shorten the text to %d characters or fewer (it has %d).", MaxLen, n))
	}
	return p
}

// Save stores the administrator's text for a part. Problems with the
// text are a *check.Error. It reports whether anything changed.
func Save(ctx context.Context, q Querier, key, body, by string, now time.Time) (Part, bool, error) {
	p, err := Get(ctx, q, key)
	if err != nil {
		return p, false, err
	}
	if err := Check(body).Err(); err != nil {
		return p, false, err
	}
	body = Normalize(body)
	if body == p.Body && p.Edited {
		return p, false, nil
	}
	if _, err := q.ExecContext(ctx, `
		INSERT INTO guides (key, body, updated_at, updated_by) VALUES (?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at,
			updated_by = excluded.updated_by`,
		key, body, now.UTC().Format(stamp), by); err != nil {
		return p, false, err
	}
	p.Body, p.Edited, p.UpdatedAt, p.UpdatedBy = body, true, now.UTC().Truncate(time.Second), by
	return p, true, nil
}

// Reset puts a part back to Lineup's default text. It reports whether
// the part had been edited.
func Reset(ctx context.Context, q Querier, key string) (bool, error) {
	if _, err := part(ctx, q, key); err != nil {
		return false, err
	}
	res, err := q.ExecContext(ctx, `DELETE FROM guides WHERE key = ?`, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
