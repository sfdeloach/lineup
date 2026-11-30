package flow

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// Unavailability is what marking an officer unavailable does (OFF-8):
// shown to the administrator before he confirms, and returned once done.
type Unavailability struct {
	Entry    unavail.Entry
	Officer  officer.Officer
	Released []Released       // his positions in upcoming services it covers
	Standby  []lineup.Service // upcoming standby lists it covers, which he leaves
	Links    int64            // unused links revoked (set once done)
	Told     bool             // he was sent the email (set once done)
}

// Drafts counts the positions in drafts that open; nobody has been told
// of a draft.
func (u Unavailability) Drafts() int {
	n := 0
	for _, r := range u.Released {
		if r.How == HowOpen {
			n++
		}
	}
	return n
}

// Published lists the positions in published lineups that are released.
func (u Unavailability) Published() []Released {
	var out []Released
	for _, r := range u.Released {
		if r.How != HowOpen {
			out = append(out, r)
		}
	}
	return out
}

// NeedsConfirm reports whether it changes anything anybody has been
// told of: a published position or a standby place (OFF-8).
func (u Unavailability) NeedsConfirm() bool { return len(u.Published()) > 0 || len(u.Standby) > 0 }

// covered keeps the services that haven't started, and that an entry
// covers.
func covered(e unavail.Entry, s lineup.Service) bool { return e.Covers(s.Date, s.Slot()) }

// PreviewUnavailable says what marking an officer unavailable with e
// would do, without changing anything.
func PreviewUnavailable(ctx context.Context, q settings.Querier, e unavail.Entry, now time.Time) (Unavailability, error) {
	o, err := officer.Get(ctx, q, e.OfficerID)
	if err != nil {
		return Unavailability{}, err
	}
	u := Unavailability{Entry: e, Officer: o}
	all, err := upcomingAssignments(ctx, q, o.ID, now)
	if err != nil {
		return u, err
	}
	var hs []held
	for _, h := range all {
		if covered(e, h.s) {
			hs = append(hs, h)
		}
	}
	if u.Released, err = released(ctx, q, hs, now); err != nil {
		return u, err
	}
	sb, err := upcoming(ctx, q, `SELECT service_id FROM standby WHERE officer_id = ?`, o.ID, now)
	if err != nil {
		return u, err
	}
	for _, s := range sb {
		if covered(e, s) {
			u.Standby = append(u.Standby, s)
		}
	}
	return u, nil
}

// ApplyUnavailable carries out a stored unavailability entry, inside the
// caller's transaction (OFF-8, GEN-2):
//
//   - his positions in draft lineups it covers open; nobody had been told;
//     draft evening lineups are picked again from the rotation (EVE-3);
//   - his positions in published lineups are released through the normal
//     process, as when an officer is deactivated: offered in tiers before
//     the deadline, sent to the administrators and the day-of lead after
//     it (CRC-7);
//   - he leaves the standby lists of the services it covers;
//   - his unused links for those services are revoked (ACC-5);
//   - he is sent one email saying what was released, if anything he had
//     been told of changed.
//
// Services that have started are left as they were. actor is who did it.
func ApplyUnavailable(ctx context.Context, tx *sql.Tx, e unavail.Entry, actor string, now time.Time) (Unavailability, error) {
	u, err := PreviewUnavailable(ctx, tx, e, now)
	if err != nil {
		return u, err
	}
	held, err := upcomingAssignments(ctx, tx, e.OfficerID, now)
	if err != nil {
		return u, err
	}
	var told []int64
	for _, h := range held {
		if !covered(e, h.s) {
			continue
		}
		if err := releaseHeld(ctx, tx, h, e.OfficerID, actor, notice.EnqueueUnavailableLate, now); err != nil {
			return u, err
		}
		if h.s.Status == lineup.Published {
			told = append(told, h.a.ID)
		}
	}
	var left []int64
	for _, s := range u.Standby {
		if err := standby.Withdraw(ctx, tx, s.ID, e.OfficerID); err != nil {
			return u, err
		}
		left = append(left, s.ID)
	}
	// Links for any covered service: his position, standby, or an offer.
	linked, err := upcoming(ctx, tx, `SELECT DISTINCT service_id FROM action_tokens
		WHERE officer_id = ? AND used_at IS NULL AND revoked_at IS NULL`, e.OfficerID, now)
	if err != nil {
		return u, err
	}
	for _, s := range linked {
		if !covered(e, s) {
			continue
		}
		n, err := token.RevokeOfficerService(ctx, tx, s.ID, e.OfficerID, now)
		if err != nil {
			return u, err
		}
		u.Links += n
	}
	// Evening drafts are picked again: the next man in the rotation order
	// takes the place he left open, and he keeps his place (EVE-3).
	if e.Evening {
		if _, err := RepickEveningDrafts(ctx, tx, e.From, e.To, actor, now); err != nil {
			return u, err
		}
	}
	if len(told) > 0 || len(left) > 0 {
		if u.Told, err = notice.EnqueueUnavailable(ctx, tx, e.ID, e.OfficerID, e.Dates(), e.Services(), told, left, now); err != nil {
			return u, err
		}
	}
	return u, nil
}

// Summary describes it in a phrase for the audit log, such as "1 draft
// position opened, 2 positions released, 1 standby list left".
func (u Unavailability) Summary() string {
	return fmt.Sprintf("%d draft %s opened, %d %s released, %d standby %s left",
		u.Drafts(), plural(u.Drafts(), "position", "positions"),
		len(u.Published()), plural(len(u.Published()), "position", "positions"),
		len(u.Standby), plural(len(u.Standby), "list", "lists"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Restored is a draft position an officer was put back in.
type Restored struct {
	Service  lineup.Service
	Position string
}

// RestoreUnavailable puts an officer back in the draft lineups a removed
// entry covered, where the base roster has him and his position is still
// open, unless another entry still covers him (GEN-2). Call it after the
// entry is deleted, in the same transaction. Published lineups are left
// as they are: he can claim an open position, or the administrator
// places him.
func RestoreUnavailable(ctx context.Context, tx *sql.Tx, e unavail.Entry, actor string, now time.Time) ([]Restored, error) {
	drafts, err := lineup.Drafts(ctx, tx, e.From)
	if err != nil {
		return nil, err
	}
	var out []Restored
	for _, s := range drafts {
		if !covered(e, s) {
			continue
		}
		if ok, err := notStarted(s, now); err != nil || !ok {
			if err != nil {
				return out, err
			}
			continue
		}
		codes, err := lineup.RestoreDraft(ctx, tx, s.ID, e.OfficerID, actor)
		if err != nil {
			return out, err
		}
		for _, c := range codes {
			out = append(out, Restored{Service: s, Position: c})
		}
	}
	// Evening drafts are picked again from the rotation order, so he
	// comes back if his place is still among those picked (EVE-3).
	if e.Evening {
		if _, err := RepickEveningDrafts(ctx, tx, e.From, e.To, actor, now); err != nil {
			return out, err
		}
	}
	return out, nil
}
