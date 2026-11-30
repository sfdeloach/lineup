package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// ErrAlreadyInactive is returned when deactivating an officer who is
// already inactive.
var ErrAlreadyInactive = errors.New("flow: officer is already inactive")

// AlertDeactivated is the alert kind raised when an officer is
// deactivated (OFF-3).
const AlertDeactivated = "officer-deactivated"

// Deactivation is what deactivating an officer does (OFF-3): shown to
// the administrator before he confirms, and returned once it is done.
type Deactivation struct {
	Officer  officer.Officer
	Released []Released       // his positions in upcoming services
	Standby  []lineup.Service // upcoming standby lists he leaves
	LeadOf   []lineup.Service // upcoming services where he is the lead by choice
	Default  bool             // he is the default day-of lead
	Roster   []string         // base-roster places he keeps, e.g. "Team A, 1st service, W8"
	Links    int64            // unused links revoked (set once done)
}

// Released is one position deactivating him opens.
type Released struct {
	Service  lineup.Service
	Position string // e.g. "L3"
	// How it is filled: offered in tiers (before the deadline), sent to
	// the administrators and the lead (after it, CRC-7), or just opened
	// (the lineup isn't published yet).
	How          string
	AssignmentID int64
}

// How a released position is filled.
const (
	HowOffered = "offered"
	HowLate    = "late"
	HowOpen    = "open"
	// HowNextRE: a pastor's spot in a published evening lineup goes to
	// the next RE in the rotation, as when the administrator removes him
	// from the entry (EVE-8).
	HowNextRE = "next-re"
)

// PreviewDeactivation says what deactivating an officer would do,
// without changing anything.
func PreviewDeactivation(ctx context.Context, q settings.Querier, officerID int64, now time.Time) (Deactivation, error) {
	o, err := officer.Get(ctx, q, officerID)
	if err != nil {
		return Deactivation{}, err
	}
	dz := Deactivation{Officer: o}
	held, err := upcomingAssignments(ctx, q, officerID, now)
	if err != nil {
		return dz, err
	}
	if dz.Released, err = released(ctx, q, held, now); err != nil {
		return dz, err
	}
	if dz.Standby, err = upcoming(ctx, q, `SELECT service_id FROM standby WHERE officer_id = ?`, officerID, now); err != nil {
		return dz, err
	}
	if dz.LeadOf, err = upcoming(ctx, q, `SELECT id FROM services WHERE day_of_lead_id = ?`, officerID, now); err != nil {
		return dz, err
	}
	def, err := dayof.Default(ctx, q)
	if err != nil {
		return dz, err
	}
	dz.Default = def == officerID
	dz.Roster, err = rosterPlaces(ctx, q, officerID)
	return dz, err
}

// DeactivateOfficer deactivates an officer in one action, inside the
// caller's transaction (OFF-3):
//
//   - each of his positions in upcoming services is released through
//     the normal process: offered in tiers before the deadline (CRC-3,
//     CRC-4), sent to the administrators and the day-of lead after it
//     (CRC-7), or simply opened in a lineup not yet published;
//   - he leaves every upcoming standby list;
//   - every unused link he holds is revoked (ACC-5), so he can't claim
//     an offer; messages still queued for him are skipped when their
//     turn comes (NOT-8);
//   - he stops being a day-of lead, of upcoming services and by default;
//   - an alert tells the administrator what was done, and which base
//     roster places he still holds (generation skips him, OFF-2).
//
// The database refuses to deactivate the last active administrator
// (ACC-3, access.ErrLastAdmin); the caller then rolls back and nothing has changed. Past
// services are left as they were. actor is who did it.
func DeactivateOfficer(ctx context.Context, tx *sql.Tx, officerID int64, actor string, now time.Time) (Deactivation, error) {
	dz, err := PreviewDeactivation(ctx, tx, officerID, now)
	if err != nil {
		return dz, err
	}
	if !dz.Officer.Active {
		return dz, ErrAlreadyInactive
	}
	// First, so the last administrator is refused before anything else.
	if err := access.SetActive(ctx, tx, person.OfficerRef(officerID), false); err != nil {
		return dz, err
	}
	dz.Officer.Active = false

	held, err := upcomingAssignments(ctx, tx, officerID, now)
	if err != nil {
		return dz, err
	}
	for _, h := range held {
		if pastorEvening(ctx, tx, h) {
			// He has left the entry, being inactive: lay it out again (EVE-8).
			e, err := evening.Get(ctx, tx, h.s.Occasion)
			if err != nil {
				return dz, err
			}
			if _, err := changePublished(ctx, tx, h.s, e, actor, now); err != nil {
				return dz, err
			}
			continue
		}
		if err := releaseHeld(ctx, tx, h, officerID, actor, notice.EnqueueDeactivatedLate, now); err != nil {
			return dz, err
		}
	}
	for _, s := range dz.Standby {
		if err := standby.Withdraw(ctx, tx, s.ID, officerID); err != nil {
			return dz, err
		}
	}
	for _, s := range dz.LeadOf {
		if err := dayof.ClearForService(ctx, tx, s.ID); err != nil {
			return dz, err
		}
	}
	if dz.Default {
		if err := dayof.ClearDefault(ctx, tx); err != nil {
			return dz, err
		}
	}
	if dz.Links, err = token.RevokeOfficer(ctx, tx, officerID, now); err != nil {
		return dz, err
	}
	key := fmt.Sprintf("%s:%d:%d", AlertDeactivated, officerID, now.Unix())
	if _, err := alert.Raise(ctx, tx, key, AlertDeactivated, dz.Summary(), now); err != nil {
		return dz, err
	}
	return dz, nil
}

// Summary describes a deactivation in a sentence or two, names only
// (ACC-7), for the administrator's alert.
func (dz Deactivation) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s was deactivated.", dz.Officer.Name)
	if len(dz.Released) == 0 {
		b.WriteString(" He held no upcoming positions.")
	} else {
		var ps []string
		for _, r := range dz.Released {
			p := r.Service.Date + " service " + fmt.Sprint(r.Service.ServiceNo) + " " + r.Position
			switch r.How {
			case HowOffered:
				p += " (being offered)"
			case HowLate:
				p += " (after the deadline: fill it by hand)"
			case HowNextRE:
				p += " (to the next elder in the rotation)"
			}
			ps = append(ps, p)
		}
		fmt.Fprintf(&b, " Positions opened: %s.", strings.Join(ps, "; "))
	}
	if dz.Default {
		b.WriteString(" There is no default day-of lead now: choose one.")
	}
	if len(dz.LeadOf) > 0 {
		fmt.Fprintf(&b, " %d service(s) he led now use the default lead.", len(dz.LeadOf))
	}
	if len(dz.Roster) > 0 {
		fmt.Fprintf(&b, " He is still on the base rosters (skipped when lineups are generated): %s.", strings.Join(dz.Roster, "; "))
	}
	return b.String()
}

// ReactivateOfficer makes an inactive officer active again. Nothing
// deactivating him did is restored: he is placed in no positions, and
// is a day-of lead only if chosen again.
func ReactivateOfficer(ctx context.Context, tx *sql.Tx, officerID int64) error {
	o, err := officer.Get(ctx, tx, officerID)
	if err != nil {
		return err
	}
	if o.Active {
		return nil
	}
	return officer.SetActive(ctx, tx, officerID, true)
}

type held struct {
	a lineup.Assignment
	s lineup.Service
}

// released says how each held position would be filled once released.
func released(ctx context.Context, q settings.Querier, hs []held, now time.Time) ([]Released, error) {
	var out []Released
	for _, h := range hs {
		how := HowOpen
		if pastorEvening(ctx, q, h) {
			how = HowNextRE
		} else if h.s.Status == lineup.Published {
			late, err := pastDeadline(ctx, q, h.s, now)
			if err != nil {
				return nil, err
			}
			how = HowOffered
			if late {
				how = HowLate
			}
		}
		out = append(out, Released{Service: h.s, Position: h.a.Position.Code, How: how, AssignmentID: h.a.ID})
	}
	return out, nil
}

// releaseHeld releases a position an officer holds, on his behalf,
// through the normal process: offered in tiers before the deadline
// (CRC-3, CRC-4), or, after it, the administrators and the day-of lead
// are told with enqueueLate (CRC-7). A position in a lineup not yet
// published simply opens. It is shared by deactivation (OFF-3) and
// unavailability (OFF-8).
func releaseHeld(ctx context.Context, tx *sql.Tx, h held, officerID int64, actor string,
	enqueueLate func(context.Context, outbox.Querier, int64, int64, time.Time) (int, error), now time.Time) error {
	if _, err := lineup.Release(ctx, tx, h.a.ID, officerID, actor); err != nil {
		return err
	}
	late, err := pastDeadline(ctx, tx, h.s, now)
	if err != nil {
		return err
	}
	if late {
		_, err := enqueueLate(ctx, tx, h.a.ID, officerID, now)
		return err
	}
	if _, err := offer.Open(ctx, tx, h.a.ID, officerID, now, false); err != nil && !errors.Is(err, offer.ErrClosed) {
		return err
	}
	return nil
}

// pastorEvening reports whether a held position is a TE's in a
// published evening lineup with an entry (EVE-8).
func pastorEvening(ctx context.Context, q settings.Querier, h held) bool {
	if h.s.Format != "evening" || h.s.Status != lineup.Published || h.s.Occasion == "" {
		return false
	}
	var office string
	q.QueryRowContext(ctx, `SELECT office FROM officers WHERE id = ?`, h.a.OfficerID).Scan(&office)
	return office == "TE"
}

// upcomingAssignments are the positions an officer holds, assigned or
// confirmed, in services not cancelled and not yet started.
func upcomingAssignments(ctx context.Context, q settings.Querier, officerID int64, now time.Time) ([]held, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT a.id FROM assignments a JOIN services s ON s.id = a.service_id
		WHERE a.officer_id = ? AND a.state IN ('assigned', 'confirmed') AND s.status <> 'cancelled'
		ORDER BY s.date, s.format, s.service_no`, officerID)
	if err != nil {
		return nil, err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, err
	}
	var out []held
	for _, id := range ids {
		a, err := lineup.GetAssignment(ctx, q, id)
		if err != nil {
			return nil, err
		}
		s, err := lineup.GetService(ctx, q, a.ServiceID)
		if err != nil {
			return nil, err
		}
		if ok, err := notStarted(s, now); err != nil || !ok {
			if err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, held{a, s})
	}
	return out, nil
}

// upcoming runs a query of service IDs for an officer and keeps those
// not cancelled and not yet started, in date order.
func upcoming(ctx context.Context, q settings.Querier, query string, officerID int64, now time.Time) ([]lineup.Service, error) {
	rows, err := q.QueryContext(ctx, query, officerID)
	if err != nil {
		return nil, err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, err
	}
	var out []lineup.Service
	for _, id := range ids {
		s, err := lineup.GetService(ctx, q, id)
		if err != nil {
			return nil, err
		}
		ok, err := notStarted(s, now)
		if err != nil {
			return nil, err
		}
		if ok && s.Status != lineup.Cancelled {
			out = append(out, s)
		}
	}
	sortServices(out)
	return out, nil
}

func notStarted(s lineup.Service, now time.Time) (bool, error) {
	starts, err := s.StartsAt()
	if err != nil {
		return false, err
	}
	return now.Before(starts), nil
}

func sortServices(ss []lineup.Service) {
	sort.Slice(ss, func(i, j int) bool {
		a, b := ss[i], ss[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		if a.Format != b.Format {
			return a.Format > b.Format // morning before evening
		}
		return a.ServiceNo < b.ServiceNo
	})
}

func scanIDs(rows *sql.Rows) ([]int64, error) {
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

// rosterPlaces names an officer's base-roster places (OFF-5).
func rosterPlaces(ctx context.Context, q settings.Querier, officerID int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT 'home position ' || p.code FROM re_home_positions h JOIN positions p ON p.id = h.position_id
		WHERE h.officer_id = ?
		UNION ALL
		SELECT * FROM (
		    SELECT 'Team ' || b.team || ', ' || CASE b.service_no WHEN 1 THEN '1st' ELSE '2nd' END || ' service, ' || p.code
		    FROM base_roster_slots b JOIN positions p ON p.id = b.position_id
		    WHERE b.officer_id = ? ORDER BY b.team, b.service_no, p.id)`, officerID, officerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
