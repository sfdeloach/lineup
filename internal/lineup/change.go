package lineup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/rotation"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// What happens to one evening position when a published lineup's entry
// changes (EVE-1, EVE-7, EVE-8).
const (
	// SpotMove: a TE moves into the spot from another TE spot, or
	// replaces a TE who no longer serves. Nobody is told (EVE-2).
	SpotMove = "move"
	// SpotDrop: a TE takes the spot from the man holding it, who is
	// dropped and told (EVE-7).
	SpotDrop = "drop"
	// SpotTake: a TE takes the spot while it is open; its offers stop.
	SpotTake = "take"
	// SpotAdd: a TE leaves the spot and the next RE in the rotation is
	// added (EVE-8).
	SpotAdd = "add"
	// SpotOpen: a TE leaves the spot and no RE can be picked, so it
	// opens (EVE-8, CRC-4).
	SpotOpen = "open"
)

// Holder is who holds an evening position: ID 0 when open.
type Holder struct {
	ID    int64
	Name  string
	State string // assigned, confirmed or open
	TE    bool
}

// SpotChange is one position that changes.
type SpotChange struct {
	Kind         string // SpotMove, SpotDrop, …
	AssignmentID int64
	Code         string
	From, To     Holder
}

// EveningChange is what changing a published evening lineup's entry
// does to it. Only the positions that change are listed, in position
// order.
type EveningChange struct {
	Service Service
	Spots   []SpotChange
	Extra   []evening.TE // TEs present beyond the three Lakeside spots (EVE-9)
	Chosen  bool         // the administrator has chosen who stands down
}

// Of returns the changes of one kind.
func (c EveningChange) Of(kind string) []SpotChange {
	var out []SpotChange
	for _, s := range c.Spots {
		if s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

// Told reports whether anyone other than a TE is affected: a man
// dropped or added, or a spot opened or taken. A change that only moves
// TEs needs no confirming and tells nobody.
func (c EveningChange) Told() bool {
	for _, s := range c.Spots {
		if s.Kind != SpotMove {
			return true
		}
	}
	return false
}

func holderOf(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, a Assignment) (Holder, error) {
	h := Holder{ID: a.OfficerID, Name: a.Name, State: a.State}
	if a.OfficerID == 0 {
		return h, nil
	}
	var office string
	if err := q.QueryRowContext(ctx, `SELECT office FROM officers WHERE id = ?`, a.OfficerID).Scan(&office); err != nil {
		return h, err
	}
	h.TE = office == "TE"
	return h, nil
}

// PlanEvening works out what an entry does to a published evening
// lineup, without changing it (EVE-1, EVE-7, EVE-8). The TEs serving
// are laid out again in transept, side, center order (EVE-2). A spot a
// TE now takes from anyone else drops him, or, if open, stops being
// offered. A spot a TE leaves goes to the next RE in the rotation who
// can be picked, as at generation (EVE-3): not unavailable, not in this
// service, and not holding a place in an earlier evening service that
// hasn't started. If nobody can be picked, it opens.
func PlanEvening(ctx context.Context, tx *sql.Tx, s Service, e evening.Entry) (EveningChange, error) {
	c := EveningChange{Service: s, Chosen: e.Chosen()}
	if s.Format != "evening" || s.Status != Published {
		return c, fmt.Errorf("lineup: service %d is %s %s, not a published evening", s.ID, s.Format, s.Status)
	}
	as, err := Assignments(ctx, tx, s.ID)
	if err != nil {
		return c, err
	}
	byCode := map[string]Assignment{}
	holders := map[string]Holder{}
	for _, a := range as {
		byCode[a.Position.Code] = a
		if holders[a.Position.Code], err = holderOf(ctx, tx, a); err != nil {
			return c, err
		}
	}
	var placed []evening.TE
	placed, c.Extra = e.Serving()
	teCodes, _ := evening.Spots(len(placed))

	var freed []string
	for i, code := range teCodes {
		a, ok := byCode[code]
		if !ok {
			return c, fmt.Errorf("lineup: service %d has no %s", s.ID, code)
		}
		from := holders[code]
		to := Holder{ID: placed[i].ID, Name: placed[i].Name, State: Confirmed, TE: true}
		kind := ""
		switch {
		case from.ID == to.ID:
			continue
		case from.TE:
			kind = SpotMove
		case from.ID == 0:
			kind = SpotTake
		default:
			kind = SpotDrop
		}
		c.Spots = append(c.Spots, SpotChange{Kind: kind, AssignmentID: a.ID, Code: code, From: from, To: to})
	}
	for _, code := range evening.REOrder {
		if !slices.Contains(teCodes, code) && holders[code].TE {
			freed = append(freed, code)
		}
	}
	if len(freed) > 0 {
		order, err := rotation.Order(ctx, tx)
		if err != nil {
			return c, err
		}
		skip, err := rotation.Skip(ctx, tx, s.Date, s.StartTime, s.ID)
		if err != nil {
			return c, err
		}
		for _, h := range holders {
			if h.ID != 0 {
				skip[h.ID] = true // already in this service, or being dropped from it
			}
		}
		picks := rotation.Pick(rotation.IDs(order), skip, len(freed))
		names := map[int64]string{}
		for _, m := range order {
			names[m.OfficerID] = m.Name
		}
		for i, code := range freed {
			sc := SpotChange{Kind: SpotOpen, AssignmentID: byCode[code].ID, Code: code, From: holders[code],
				To: Holder{State: Open}}
			if i < len(picks) {
				sc.Kind = SpotAdd
				sc.To = Holder{ID: picks[i], Name: names[picks[i]], State: Assigned}
			}
			c.Spots = append(c.Spots, sc)
		}
	}
	slices.SortStableFunc(c.Spots, func(a, b SpotChange) int {
		return slices.Index(codeSort, a.Code) - slices.Index(codeSort, b.Code)
	})
	return c, nil
}

// codeSort is the evening positions in display order.
var codeSort = []string{"LT", "LS", "LC", "WT", "WS", "WC"}

// ApplyEvening makes the changes PlanEvening worked out, recording each
// in the lineup's history (CRC-1) as actor. Every changed position is
// emptied first, so nobody is ever in the service twice (OFF-5).
// Notices, links and offers are the caller's.
func ApplyEvening(ctx context.Context, tx *sql.Tx, c EveningChange, actor string) error {
	for _, sc := range c.Spots {
		if sc.From.ID == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE assignments SET state = 'open', officer_id = NULL, updated_by = ?,
			    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE id = ? AND officer_id = ?`, actor, sc.AssignmentID, sc.From.ID); err != nil {
			return err
		}
		if err := recordEvent(ctx, tx, sc.AssignmentID, sc.From.State, Open, sc.From.ID, actor); err != nil {
			return err
		}
	}
	for _, sc := range c.Spots {
		if sc.To.ID == 0 {
			continue
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE assignments SET state = ?, officer_id = ?, updated_by = ?,
			    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE id = ? AND state = 'open'`, sc.To.State, sc.To.ID, actor, sc.AssignmentID)
		if err != nil {
			return fmt.Errorf("evening %s: %w", sc.Code, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("lineup: evening %s changed while being changed", sc.Code)
		}
		if err := recordEvent(ctx, tx, sc.AssignmentID, Open, sc.To.State, sc.To.ID, actor); err != nil {
			return err
		}
	}
	return nil
}

var (
	// ErrNotDeacon is returned when placing someone other than an active
	// deacon by the deacon override (EVE-12).
	ErrNotDeacon = errors.New("lineup: only an active deacon can be placed this way")
	// ErrNotPublishedEvening is returned when placing a deacon in a
	// position that isn't in a published evening lineup (EVE-12).
	ErrNotPublishedEvening = errors.New("lineup: deacons are placed only in a published evening lineup")
)

// PlaceDeacon gives an open position in a published evening lineup to
// an active deacon, assigned and unconfirmed, by the administrator's
// override (EVE-12, CRC-4). He must be available that evening (OFF-7)
// and not already in the service (OFF-5). Notices and offers are the
// caller's.
func PlaceDeacon(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string) (Assignment, error) {
	a, err := GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, err
	}
	s, err := GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, err
	}
	switch {
	case s.Status == Cancelled || a.State == Cancelled:
		return a, ErrServiceCancelled
	case s.Format != "evening" || s.Status != Published:
		return a, ErrNotPublishedEvening
	case a.State != Open:
		return a, ErrFilled
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM officers WHERE id = ? AND office = 'DEACON' AND active = 1`,
		officerID).Scan(&n); err != nil {
		return a, err
	}
	if n == 0 {
		return a, ErrNotDeacon
	}
	if away, err := unavail.Unavailable(ctx, tx, officerID, s.Date, s.Slot()); err != nil {
		return a, err
	} else if away {
		return a, unavail.ErrUnavailable
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE service_id = ? AND officer_id = ?`,
		s.ID, officerID).Scan(&n); err != nil {
		return a, err
	}
	if n > 0 {
		return a, ErrAlreadyServing
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE assignments SET state = 'assigned', officer_id = ?, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ? AND state = 'open'`, officerID, actor, a.ID)
	if err != nil {
		return a, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return a, ErrFilled
	}
	if err := recordEvent(ctx, tx, a.ID, Open, Assigned, officerID, actor); err != nil {
		return a, err
	}
	return GetAssignment(ctx, tx, a.ID)
}
