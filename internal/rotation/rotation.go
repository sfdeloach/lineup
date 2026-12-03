// Package rotation keeps the evening rotation order (EVE-3 to EVE-5,
// EVE-10): REs are picked service by service from the front, skipping
// men who are unavailable (who keep their place), and move to the back
// only once they have served.
package rotation

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Member is one active RE in the order.
type Member struct {
	OfficerID int64
	Name      string
	Place     int // 1 is next; places count active REs only
}

// Order returns the active REs in rotation order. An active RE with no
// place yet (new) comes at the back, in the order he was added (EVE-5).
// It changes nothing.
func Order(ctx context.Context, q Querier) ([]Member, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT o.id, o.name FROM officers o LEFT JOIN rotation r ON r.officer_id = o.id
		WHERE o.office = 'RE' AND o.active = 1
		ORDER BY r.place IS NULL, r.place, o.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		m := Member{Place: len(out) + 1}
		if err := rows.Scan(&m.OfficerID, &m.Name); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// IDs is the order as officer IDs.
func IDs(ms []Member) []int64 {
	ids := make([]int64, len(ms))
	for i, m := range ms {
		ids[i] = m.OfficerID
	}
	return ids
}

// Sync gives every active RE without a place one at the back, in the
// order they were added (EVE-5).
func Sync(ctx context.Context, q Querier) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO rotation (officer_id, place)
		SELECT o.id, (SELECT coalesce(max(place), 0) FROM rotation) + row_number() OVER (ORDER BY o.id)
		FROM officers o
		WHERE o.office = 'RE' AND o.active = 1 AND o.id NOT IN (SELECT officer_id FROM rotation)`)
	return err
}

// Pick takes the first n men in order who aren't in skip (EVE-3). Men
// skipped keep their place. It may return fewer than n.
func Pick(order []int64, skip map[int64]bool, n int) []int64 {
	var out []int64
	for _, id := range order {
		if len(out) == n {
			break
		}
		if !skip[id] {
			out = append(out, id)
		}
	}
	return out
}

// Back moves the men who served to the back of order, keeping their
// order among themselves (EVE-4). It returns a new slice.
func Back(order []int64, served []int64) []int64 {
	out := make([]int64, 0, len(order))
	var moved []int64
	for _, id := range order {
		if slices.Contains(served, id) {
			moved = append(moved, id)
		} else {
			out = append(out, id)
		}
	}
	return append(out, moved...)
}

// Skip returns the REs who can't be picked for an evening service on
// date starting at start (HH:MM): those unavailable for the evening
// (EVE-3), and those already holding a position in an earlier evening
// service that hasn't moved them to the back yet, so nobody is picked
// twice before he has served once. serviceID is the service being
// picked for (0 if none yet), left out of the second test.
func Skip(ctx context.Context, q Querier, date, start string, serviceID int64) (map[int64]bool, error) {
	skip, err := unavail.Who(ctx, q, date, unavail.Evening)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT a.officer_id FROM assignments a JOIN services s ON s.id = a.service_id
		WHERE s.format = 'evening' AND s.status <> 'cancelled' AND s.rotated_at IS NULL AND s.id <> ?
		  AND (s.date || ' ' || coalesce(s.start_time, '')) < (? || ' ' || ?)
		  AND a.state IN ('assigned', 'confirmed') AND a.officer_id IS NOT NULL`, serviceID, date, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		skip[id] = true
	}
	return skip, rows.Err()
}

// Picks returns the next n REs for an evening service (EVE-3).
func Picks(ctx context.Context, q Querier, date, start string, serviceID int64, n int) ([]int64, error) {
	order, err := Order(ctx, q)
	if err != nil {
		return nil, err
	}
	skip, err := Skip(ctx, q, date, start, serviceID)
	if err != nil {
		return nil, err
	}
	return Pick(IDs(order), skip, n), nil
}

// all is every row of the order, active or not, by place.
func all(ctx context.Context, q Querier) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT officer_id FROM rotation ORDER BY place`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// write numbers the whole order 1… as given. Places are unique, so they
// are first moved out of the way.
func write(ctx context.Context, q Querier, ids []int64) error {
	if _, err := q.ExecContext(ctx, `UPDATE rotation SET place = -place - 1000000`); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := q.ExecContext(ctx, `UPDATE rotation SET place = ? WHERE officer_id = ?`, i+1, id); err != nil {
			return err
		}
	}
	return nil
}

// rearrange puts the active REs in a new order, given as the active
// order (all active REs, each once). Each inactive man or former RE
// stays behind the active man he followed, so as men ahead of him move
// back he moves up with the line, and a returning RE comes back where he
// was (EVE-5).
func rearrange(ctx context.Context, q Querier, active []int64) error {
	rows, err := all(ctx, q)
	if err != nil {
		return err
	}
	isActive := map[int64]bool{}
	for _, id := range active {
		isActive[id] = true
	}
	var lead []int64              // inactive men before any active one
	behind := map[int64][]int64{} // inactive men following each active one
	var prev int64
	for _, id := range rows {
		switch {
		case isActive[id]:
			prev = id
		case prev == 0:
			lead = append(lead, id)
		default:
			behind[prev] = append(behind[prev], id)
		}
	}
	out := lead
	for _, id := range active {
		out = append(out, id)
		out = append(out, behind[id]...)
	}
	if len(out) != len(rows) {
		return fmt.Errorf("rotation: %d men placed, want %d", len(out), len(rows))
	}
	return write(ctx, q, out)
}

// Check returns what's wrong with new places for the active REs, keyed
// by officer ID: each must be a whole number from 1 to the number of
// REs. A problem is reported under the field "place-ID".
func Check(order []Member, places map[int64]string) check.Problems {
	p := check.Problems{}
	for _, m := range order {
		n, err := strconv.Atoi(places[m.OfficerID])
		if err != nil || n < 1 || n > len(order) {
			p.Add(Field(m.OfficerID), fmt.Sprintf("Enter a place from 1 to %d for %s.", len(order), m.Name))
		}
	}
	return p
}

// Field is the form field of an RE's place.
func Field(officerID int64) string { return fmt.Sprintf("place-%d", officerID) }

// Reorder sorts the order by the places entered, each a whole number
// (EVE-10). A man moved to a place someone else keeps lands on it: one
// moved up goes ahead of the man already there, one moved down goes
// behind him. Otherwise ties keep their current order.
func Reorder(order []Member, places map[int64]int) []int64 {
	idx := slices.Clone(order)
	way := func(m Member) int { return cmp.Compare(places[m.OfficerID], m.Place) } // -1 up, 0 kept, 1 down
	slices.SortStableFunc(idx, func(a, b Member) int {
		return cmp.Or(cmp.Compare(places[a.OfficerID], places[b.OfficerID]), cmp.Compare(way(a), way(b)))
	})
	return IDs(idx)
}

// SetOrder moves the active REs to the places entered (EVE-5, EVE-10):
// they are renumbered by those places (Reorder).
// A refused set of places comes back as a *check.Error. It returns the
// order before and after.
func SetOrder(ctx context.Context, q Querier, places map[int64]string) (before, after []Member, err error) {
	if err := Sync(ctx, q); err != nil {
		return nil, nil, err
	}
	before, err = Order(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	if err := Check(before, places).Err(); err != nil {
		return before, nil, err
	}
	nums := map[int64]int{}
	for _, m := range before {
		nums[m.OfficerID], _ = strconv.Atoi(places[m.OfficerID]) // checked above
	}
	if err := rearrange(ctx, q, Reorder(before, nums)); err != nil {
		return before, nil, err
	}
	after, err = Order(ctx, q)
	return before, after, err
}

const stamp = "2006-01-02T15:04:05Z"

// Advance moves the REs who served in an evening service to the back of
// the order, keeping their order among themselves (EVE-4, EVE-6), and
// marks the service so it happens once. It runs at the end of the
// service day: a man served if he holds a position and was checked in
// (DAY-2); if nobody in the service was checked in, holding a position
// counts as serving. A man who released isn't holding it, so he keeps
// his place. It returns the men moved; nothing for a service already
// advanced, cancelled or not evening.
func Advance(ctx context.Context, q Querier, serviceID int64, now time.Time) ([]int64, error) {
	res, err := q.ExecContext(ctx, `UPDATE services SET rotated_at = ?
		WHERE id = ? AND format = 'evening' AND status = 'published' AND rotated_at IS NULL`,
		now.UTC().Format(stamp), serviceID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	if err := Sync(ctx, q); err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT a.officer_id FROM assignments a JOIN officers o ON o.id = a.officer_id
		JOIN rotation r ON r.officer_id = a.officer_id
		WHERE a.service_id = ? AND a.state IN ('assigned', 'confirmed') AND o.office = 'RE'
		AND (a.officer_id IN (SELECT officer_id FROM check_ins WHERE service_id = a.service_id)
			OR NOT EXISTS (SELECT 1 FROM check_ins WHERE service_id = a.service_id))
		ORDER BY r.place`, serviceID)
	if err != nil {
		return nil, err
	}
	var served []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		served = append(served, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(served) == 0 {
		return nil, err
	}
	ids, err := all(ctx, q)
	if err != nil {
		return nil, err
	}
	return served, write(ctx, q, Back(ids, served))
}
