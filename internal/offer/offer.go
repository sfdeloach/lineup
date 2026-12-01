// Package offer offers open positions in tiers until one is claimed
// (CRC-3 to CRC-6, CRC-10, NOT-4).
//
// Each open position has an opening with its own clock:
//
//   - Morning: tier 1, that service's standby volunteers, all at once
//     (CRC-5); tier 2, the on-duty team's deacons; tier 3, the off-duty
//     deacons. REs aren't notified (CRC-3).
//   - Evening: tier 1, standby; tier 2, every active RE not already
//     serving (CRC-4).
//
// The next tier is due 24 hours after the current one began, or 4 hours
// into the last 72 hours before the service, whichever is first (CRC-6;
// see NextDue). A tier with nobody in it moves on at once, except the
// standby tier of a position already open at publishing, which waits so
// men answering the standby invitation get the first offer. Nobody is
// offered the same opening twice, nobody is offered a position in a
// service he already serves, and a man who released it, or was removed
// or dropped from it, isn't offered it back, by this opening or a later
// one. Offers stop at the deadline (REC-1).
//
// Sweep, run on every scheduler tick, moves due openings on. Each
// opening moves in its own transaction, with its offers queued in the
// outbox in the same transaction, so a crash never sends a tier twice.
package offer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Tiers.
const (
	Standby = 1 // the service's standby volunteers (STB-5)
	Second  = 2 // morning: on-duty deacons; evening: REs not serving
	Third   = 3 // morning: off-duty deacons
)

// Opening statuses.
const (
	StatusOpen   = "open"
	StatusFilled = "filled"
	StatusClosed = "closed"
)

// Waits (CRC-6).
const (
	Wait      = 24 * time.Hour
	ShortWait = 4 * time.Hour
	Window    = 72 * time.Hour // before the service, waits shorten
)

// Grace is how late a tier may go out before the administrator is
// alerted (NFR-7), as for scheduled jobs.
const Grace = 10 * time.Minute

const stamp = "2006-01-02T15:04:05Z"

// ErrClosed is returned when opening a position after the deadline, or
// in a service that isn't published.
var ErrClosed = errors.New("offer: offers are closed for this service")

// Last is the last tier for a format.
func Last(format string) int {
	if format == "evening" {
		return Second
	}
	return Third
}

// NextDue is when the tier that began at start moves on, for a service
// that begins at service (CRC-6): 24 hours later, or 4 hours after the
// later of start and the 72-hour mark, whichever is first.
func NextDue(start, service time.Time) time.Time {
	long := start.Add(Wait)
	from := service.Add(-Window)
	if start.After(from) {
		from = start
	}
	short := from.Add(ShortWait)
	if short.Before(long) {
		return short
	}
	return long
}

// Opening is one open position being offered.
type Opening struct {
	ID            int64
	AssignmentID  int64
	ServiceID     int64
	OpenedAt      time.Time
	ReleasedBy    int64 // officer ID; 0 if vacant at publishing
	Tier          int
	TierStartedAt time.Time
	NextAt        time.Time // zero when no tier is left
	Status        string
	Note          string
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier = standby.Querier

const cols = `SELECT id, assignment_id, service_id, opened_at, coalesce(released_by, 0), tier, tier_started_at,
	coalesce(next_at, ''), status, coalesce(note, '') FROM openings`

func scan(r interface{ Scan(...any) error }) (Opening, error) {
	var o Opening
	var opened, started, next string
	if err := r.Scan(&o.ID, &o.AssignmentID, &o.ServiceID, &opened, &o.ReleasedBy, &o.Tier, &started, &next, &o.Status, &o.Note); err != nil {
		return o, err
	}
	o.OpenedAt, _ = time.Parse(stamp, opened)
	o.TierStartedAt, _ = time.Parse(stamp, started)
	if next != "" {
		o.NextAt, _ = time.Parse(stamp, next)
	}
	return o, nil
}

func get(ctx context.Context, q Querier, id int64) (Opening, error) {
	return scan(q.QueryRowContext(ctx, cols+` WHERE id = ?`, id))
}

// ForService returns a service's openings, newest first.
func ForService(ctx context.Context, q Querier, serviceID int64) ([]Opening, error) {
	rows, err := q.QueryContext(ctx, cols+` WHERE service_id = ? ORDER BY id DESC`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var os []Opening
	for rows.Next() {
		o, err := scan(rows)
		if err != nil {
			return nil, err
		}
		os = append(os, o)
	}
	return os, rows.Err()
}

// OpenFor returns the open opening for a position, if any.
func OpenFor(ctx context.Context, q Querier, assignmentID int64) (Opening, bool, error) {
	o, err := scan(q.QueryRowContext(ctx, cols+` WHERE assignment_id = ? AND status = 'open'`, assignmentID))
	if errors.Is(err, sql.ErrNoRows) {
		return o, false, nil
	}
	return o, err == nil, err
}

// times are a service's start and deadline.
type times struct {
	start, deadline time.Time
}

func serviceTimes(ctx context.Context, q Querier, s lineup.Service) (times, error) {
	start, err := s.StartsAt()
	if err != nil {
		return times{}, err
	}
	deadline, err := notice.Deadline(ctx, q, s)
	return times{start, deadline}, err
}

// Open starts offering an open position (CRC-3, CRC-4, CRC-10), inside
// the caller's transaction: standby volunteers are offered it at once.
// releasedBy is the officer who released it, never offered it back; 0
// for a position vacant at publishing. atPublish holds the standby tier
// for its full wait even when nobody is on standby yet. It returns
// ErrClosed after the deadline, when the release is handled by CRC-7
// instead.
func Open(ctx context.Context, tx *sql.Tx, assignmentID, releasedBy int64, now time.Time, atPublish bool) (Opening, error) {
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return Opening{}, err
	}
	if a.State != lineup.Open {
		return Opening{}, fmt.Errorf("offer: %s is %s, not open", a.Position.Code, a.State)
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return Opening{}, err
	}
	t, err := serviceTimes(ctx, tx, s)
	if err != nil {
		return Opening{}, err
	}
	if s.Status != lineup.Published || s.Frozen() || !now.Before(t.deadline) {
		return Opening{}, ErrClosed
	}
	if o, ok, err := OpenFor(ctx, tx, assignmentID); err != nil || ok {
		return o, err // already being offered
	}
	n := now.UTC().Format(stamp)
	var by any
	if releasedBy != 0 {
		by = releasedBy
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO openings (assignment_id, service_id, opened_at, released_by, tier, tier_started_at)
		VALUES (?, ?, ?, ?, 1, ?)`, a.ID, s.ID, n, by, n)
	if err != nil {
		return Opening{}, err
	}
	id, _ := res.LastInsertId()
	o, err := get(ctx, tx, id)
	if err != nil {
		return o, err
	}
	sent, err := offerTier(ctx, tx, o, s, Standby, now)
	if err != nil {
		return o, err
	}
	if sent == 0 && !atPublish {
		return advance(ctx, tx, o, s, t, now)
	}
	if err := setNext(ctx, tx, o.ID, Standby, now, NextDue(now, t.start)); err != nil {
		return o, err
	}
	return get(ctx, tx, o.ID)
}

// advance moves an opening to its next tier with anyone in it, offering
// it to them. With no tier left, the opening stays open with no next
// time; anyone eligible may still claim it (CRC-9).
func advance(ctx context.Context, tx *sql.Tx, o Opening, s lineup.Service, t times, now time.Time) (Opening, error) {
	tier := o.Tier
	for {
		tier++
		if tier > Last(s.Format) {
			_, err := tx.ExecContext(ctx, `UPDATE openings SET next_at = NULL, note = 'every tier offered' WHERE id = ?`, o.ID)
			if err != nil {
				return o, err
			}
			return get(ctx, tx, o.ID)
		}
		sent, err := offerTier(ctx, tx, o, s, tier, now)
		if err != nil {
			return o, err
		}
		if sent > 0 {
			if err := setNext(ctx, tx, o.ID, tier, now, NextDue(now, t.start)); err != nil {
				return o, err
			}
			return get(ctx, tx, o.ID)
		}
	}
}

func setNext(ctx context.Context, tx *sql.Tx, id int64, tier int, started, next time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE openings SET tier = ?, tier_started_at = ?, next_at = ? WHERE id = ?`,
		tier, started.UTC().Format(stamp), next.UTC().Format(stamp), id)
	return err
}

// Recipients lists who a tier of an opening goes to now, in a stable
// order: standby in sign-up order, others by name. Men already offered
// it, already serving in the service, no longer active, unavailable for
// the service (OFF-7), or who have held the position and let it go
// (NOT-4) are left out.
func Recipients(ctx context.Context, q Querier, o Opening, s lineup.Service, tier int) ([]officer.Officer, error) {
	var cands []officer.Officer
	switch {
	case tier == Standby:
		es, err := standby.List(ctx, q, s.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			cands = append(cands, e.Officer)
		}
	case tier > Last(s.Format):
		return nil, nil
	default:
		all, err := officer.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, x := range all {
			if inTier(x, s, tier) {
				cands = append(cands, x)
			}
		}
	}
	away, err := unavail.Who(ctx, q, s.Date, s.Slot())
	if err != nil {
		return nil, err
	}
	var out []officer.Officer
	for _, x := range cands {
		if !x.Active || x.ID == o.ReleasedBy || away[x.ID] {
			continue
		}
		serving, err := standby.Serving(ctx, q, s.ID, x.ID)
		if err != nil {
			return nil, err
		}
		var offered int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM offers WHERE opening_id = ? AND officer_id = ?`,
			o.ID, x.ID).Scan(&offered); err != nil {
			return nil, err
		}
		// A man who let this position go (released, removed, dropped) is
		// never offered it again, even by a later opening (NOT-4).
		var left int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM assignment_events
			WHERE assignment_id = ? AND officer_id = ? AND to_state = 'open' AND from_state IN ('assigned', 'confirmed')`,
			o.AssignmentID, x.ID).Scan(&left); err != nil {
			return nil, err
		}
		if !serving && offered == 0 && left == 0 {
			out = append(out, x)
		}
	}
	return out, nil
}

// inTier reports whether an officer belongs to a tier after standby.
func inTier(x officer.Officer, s lineup.Service, tier int) bool {
	if s.Format == "evening" {
		return tier == Second && x.Office == officer.RE // CRC-4
	}
	if x.Office != officer.Deacon { // CRC-3: REs aren't notified
		return false
	}
	if tier == Second {
		return x.Team == s.DeaconTeam
	}
	return x.Team != s.DeaconTeam
}

// offerTier records and queues a tier's offers. It returns how many.
func offerTier(ctx context.Context, tx *sql.Tx, o Opening, s lineup.Service, tier int, now time.Time) (int, error) {
	rs, err := Recipients(ctx, tx, o, s, tier)
	if err != nil {
		return 0, err
	}
	for _, x := range rs {
		if err := offerTo(ctx, tx, o, x.ID, tier, now); err != nil {
			return 0, err
		}
	}
	return len(rs), nil
}

func offerTo(ctx context.Context, tx *sql.Tx, o Opening, officerID int64, tier int, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO offers (opening_id, officer_id, tier, offered_at) VALUES (?, ?, ?, ?)`,
		o.ID, officerID, tier, now.UTC().Format(stamp)); err != nil {
		return err
	}
	_, err := notice.EnqueueOffer(ctx, tx, o.ID, o.AssignmentID, officerID, now)
	return err
}

// OfferNewStandby offers a man who has just joined a service's standby
// list every opening in that service already being offered, before the
// deadline (STB-5). Call it in the transaction that adds him.
func OfferNewStandby(ctx context.Context, tx *sql.Tx, serviceID, officerID int64, now time.Time) (int, error) {
	s, err := lineup.GetService(ctx, tx, serviceID)
	if err != nil {
		return 0, err
	}
	t, err := serviceTimes(ctx, tx, s)
	if err != nil {
		return 0, err
	}
	if s.Status != lineup.Published || s.Frozen() || !now.Before(t.deadline) {
		return 0, nil
	}
	os, err := ForService(ctx, tx, serviceID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range os {
		if o.Status != StatusOpen {
			continue
		}
		rs, err := Recipients(ctx, tx, o, s, Standby)
		if err != nil {
			return n, err
		}
		for _, x := range rs {
			if x.ID != officerID {
				continue
			}
			if err := offerTo(ctx, tx, o, x.ID, Standby, now); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// Fill marks a position's opening filled when it is claimed (CRC-8).
func Fill(ctx context.Context, tx *sql.Tx, assignmentID int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE openings SET status = 'filled', next_at = NULL, closed_at = ?
		WHERE assignment_id = ? AND status = 'open'`, now.UTC().Format(stamp), assignmentID)
	return err
}

// Close stops offering every open position in a service, such as when
// the lineup freezes at the deadline (REC-1).
func Close(ctx context.Context, tx *sql.Tx, serviceID int64, note string, now time.Time) (int, error) {
	res, err := tx.ExecContext(ctx, `UPDATE openings SET status = 'closed', next_at = NULL, closed_at = ?, note = ?
		WHERE service_id = ? AND status = 'open'`, now.UTC().Format(stamp), note, serviceID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Stats counts what a sweep did.
type Stats struct {
	Moved, Closed int
}

// Sweep moves on every opening whose next tier is due (CRC-3, CRC-4,
// CRC-6). An opening whose position is no longer open, or whose service
// is cancelled, frozen or past its deadline, is closed instead. A tier
// that goes out more than Grace late, after downtime, alerts the
// administrator (NFR-7).
func Sweep(ctx context.Context, d *sql.DB, now time.Time) (Stats, error) {
	var st Stats
	rows, err := d.QueryContext(ctx, `SELECT id FROM openings WHERE status = 'open' AND next_at IS NOT NULL
		AND next_at <= ? ORDER BY next_at, id`, now.UTC().Format(stamp))
	if err != nil {
		return st, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return st, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	// One opening's failure doesn't hold up the others; it is tried again
	// on the next tick.
	var errs []error
	for _, id := range ids {
		if err := sweepOne(ctx, d, id, now, &st); err != nil {
			errs = append(errs, fmt.Errorf("offer: opening %d: %w", id, err))
		}
	}
	return st, errors.Join(errs...)
}

func sweepOne(ctx context.Context, d *sql.DB, id int64, now time.Time, st *Stats) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	o, err := get(ctx, tx, id)
	if err != nil {
		return err
	}
	if o.Status != StatusOpen || o.NextAt.IsZero() || now.Before(o.NextAt) {
		return nil // handled meanwhile
	}
	a, err := lineup.GetAssignment(ctx, tx, o.AssignmentID)
	if err != nil {
		return err
	}
	s, err := lineup.GetService(ctx, tx, o.ServiceID)
	if err != nil {
		return err
	}
	t, err := serviceTimes(ctx, tx, s)
	if err != nil {
		return err
	}
	var reason string
	switch {
	case a.State != lineup.Open:
		reason = "position no longer open"
	case s.Status != lineup.Published:
		reason = "service " + s.Status
	case s.Frozen() || !now.Before(t.deadline):
		reason = "deadline passed"
	}
	if reason != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE openings SET status = 'closed', next_at = NULL, closed_at = ?, note = ?
			WHERE id = ?`, now.UTC().Format(stamp), reason, o.ID); err != nil {
			return err
		}
		st.Closed++
		return tx.Commit()
	}
	if late := now.Sub(o.NextAt); late > Grace {
		if _, err := alert.Raise(ctx, tx, fmt.Sprintf("offer-late:%d:%d", o.ID, o.Tier+1), alert.OfferLate,
			fmt.Sprintf("%s %s: the next offers went out %s late.", s.Date, a.Position.Code, late.Round(time.Minute)),
			now); err != nil {
			return err
		}
	}
	if _, err := advance(ctx, tx, o, s, t, now); err != nil {
		return err
	}
	st.Moved++
	return tx.Commit()
}

// CloseFor stops offering one position, such as when a pastor takes it
// (EVE-7) or the administrator places a deacon in it (EVE-12). Claim
// links for it then find it filled.
func CloseFor(ctx context.Context, tx *sql.Tx, assignmentID int64, note string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE openings SET status = 'closed', next_at = NULL, closed_at = ?, note = ?
		WHERE assignment_id = ? AND status = 'open'`, now.UTC().Format(stamp), note, assignmentID)
	return err
}
