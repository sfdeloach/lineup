// Package evening keeps what the administrator enters for each evening
// service, the preacher and the TEs present (EVE-1), and works out which
// evening positions the TEs take and which go to REs (EVE-2).
package evening

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ErrNotEntered is returned for an evening service with nothing entered.
var ErrNotEntered = errors.New("evening: the preacher and TEs present haven't been entered")

// TE is a teaching elder present at the service.
type TE struct {
	ID   int64
	Name string
}

// Entry is one evening service's preacher and TEs present (EVE-1).
type Entry struct {
	Occasion     string // the calendar occasion key, such as 2027-01-evening
	PreacherID   int64  // 0 when a guest preaches
	PreacherName string
	Guest        bool
	TEs          []TE // present and still active, by name; may include the preacher
	EnteredAt    string
	EnteredBy    string
}

// Preacher is how the preacher is written: his name, or "a guest preacher".
func (e Entry) Preacher() string {
	if e.Guest {
		return "a guest preacher"
	}
	return e.PreacherName
}

// Present reports whether a TE is entered as present.
func (e Entry) Present(id int64) bool {
	return slices.ContainsFunc(e.TEs, func(t TE) bool { return t.ID == id })
}

// MaxTEs is how many Lakeside spots TEs can take (EVE-2).
const MaxTEs = 3

// Serving splits the TEs present into those who serve Lakeside and any
// beyond the three spots (EVE-2, EVE-9). The preacher stays in the
// pulpit, so he is left out. TEs are taken by name.
func (e Entry) Serving() (placed, extra []TE) {
	for _, t := range e.TEs {
		if t.ID == e.PreacherID {
			continue
		}
		if len(placed) < MaxTEs {
			placed = append(placed, t)
		} else {
			extra = append(extra, t)
		}
	}
	return placed, extra
}

// TEOrder is the order in which TEs fill Lakeside: transept first, so a
// pastor serves the pastor in the pulpit (EVE-2).
var TEOrder = []string{"LT", "LS", "LC"}

// REOrder is the order in which REs picked from the rotation fill the
// positions TEs don't take: all of Wayside, then Lakeside from center
// inward. The RE picked last therefore holds the spot the next TE would
// take (EVE-7).
var REOrder = []string{"WT", "WS", "WC", "LC", "LS", "LT"}

// Spots gives the position codes TEs take and those left to REs, in the
// order they are filled, for n TEs serving (EVE-2).
func Spots(n int) (te, re []string) {
	n = max(0, min(n, MaxTEs))
	te = slices.Clone(TEOrder[:n])
	for _, c := range REOrder {
		if !slices.Contains(te, c) {
			re = append(re, c)
		}
	}
	return te, re
}

// Check returns what's wrong with an entry, by form field: "preacher"
// and "tes".
func Check(ctx context.Context, q Querier, e Entry) (check.Problems, error) {
	p := check.Problems{}
	switch {
	case e.Guest && e.PreacherID != 0:
		p.Add("preacher", "Choose either a pastor or a guest preacher.")
	case !e.Guest && e.PreacherID == 0:
		p.Add("preacher", "Choose who preaches, or a guest preacher.")
	case e.PreacherID != 0:
		ok, err := activeTE(ctx, q, e.PreacherID)
		if err != nil {
			return nil, err
		}
		if !ok {
			p.Add("preacher", "Choose a pastor from the list. Only active pastors can be chosen.")
		}
	}
	for _, t := range e.TEs {
		ok, err := activeTE(ctx, q, t.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			p.Add("tes", "Tick pastors from the list only. Only active pastors can be present.")
		}
	}
	return p, nil
}

func activeTE(ctx context.Context, q Querier, id int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM officers WHERE id = ? AND office = 'TE' AND active = 1`, id).Scan(&n)
	return n == 1, err
}

const stamp = "2006-01-02T15:04:05Z"

// Save checks an entry and stores it, replacing any earlier one for the
// occasion. A refused entry comes back as a *check.Error. by is who
// entered it.
func Save(ctx context.Context, q Querier, e Entry, by string, now time.Time) (Entry, error) {
	p, err := Check(ctx, q, e)
	if err != nil {
		return e, err
	}
	if err := p.Err(); err != nil {
		return e, err
	}
	var preacher any
	if e.PreacherID != 0 {
		preacher = e.PreacherID
	}
	if _, err := q.ExecContext(ctx, `
		INSERT INTO evening_entries (occasion, preacher_id, guest, entered_at, entered_by) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (occasion) DO UPDATE SET preacher_id = excluded.preacher_id, guest = excluded.guest,
			entered_at = excluded.entered_at, entered_by = excluded.entered_by`,
		e.Occasion, preacher, e.Guest, now.UTC().Format(stamp), by); err != nil {
		return e, err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM evening_tes WHERE occasion = ?`, e.Occasion); err != nil {
		return e, err
	}
	for _, t := range e.TEs {
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO evening_tes (occasion, officer_id) VALUES (?, ?)`,
			e.Occasion, t.ID); err != nil {
			return e, err
		}
	}
	return Get(ctx, q, e.Occasion)
}

// Get returns an occasion's entry, or ErrNotEntered.
func Get(ctx context.Context, q Querier, occasion string) (Entry, error) {
	e := Entry{Occasion: occasion}
	var preacher sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT e.preacher_id, coalesce(o.name, ''), e.guest, e.entered_at, e.entered_by
		FROM evening_entries e LEFT JOIN officers o ON o.id = e.preacher_id WHERE e.occasion = ?`, occasion).
		Scan(&preacher, &e.PreacherName, &e.Guest, &e.EnteredAt, &e.EnteredBy)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotEntered
	}
	if err != nil {
		return e, err
	}
	e.PreacherID = preacher.Int64
	rows, err := q.QueryContext(ctx, `
		SELECT o.id, o.name FROM evening_tes t JOIN officers o ON o.id = t.officer_id
		WHERE t.occasion = ? AND o.active = 1 ORDER BY o.name, o.id`, occasion)
	if err != nil {
		return e, err
	}
	defer rows.Close()
	for rows.Next() {
		var t TE
		if err := rows.Scan(&t.ID, &t.Name); err != nil {
			return e, err
		}
		e.TEs = append(e.TEs, t)
	}
	return e, rows.Err()
}

// Entered reports whether an occasion's entry has been saved (GEN-5).
func Entered(ctx context.Context, q Querier, occasion string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM evening_entries WHERE occasion = ?`, occasion).Scan(&n)
	return n > 0, err
}

// Names lists TEs' names, such as "Pastor Allen and Pastor Cole".
func Names(ts []TE) string {
	ns := make([]string, len(ts))
	for i, t := range ts {
		ns[i] = t.Name
	}
	switch len(ns) {
	case 0:
		return "none"
	case 1:
		return ns[0]
	}
	return strings.Join(ns[:len(ns)-1], ", ") + " and " + ns[len(ns)-1]
}
