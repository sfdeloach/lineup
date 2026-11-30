package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/dayof"
	"github.com/sfdeloach/lineup/internal/evening"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// ErrEveningStarted is returned when changing an evening service that
// has started.
var ErrEveningStarted = errors.New("flow: the evening service has started; its lineup can't be changed")

// EveningEffect is what changing a published evening lineup did, or
// would do (EVE-7, EVE-8): the positions that change, whether it came
// after the deadline, and the day-of lead told then ("" if none).
type EveningEffect struct {
	Change lineup.EveningChange
	Late   bool
	Lead   string
	Lines  []string // each change in words, for the administrator
}

// changePublished applies an entry to a published evening lineup inside
// the caller's transaction (EVE-1, EVE-7, EVE-8): a man dropped is told
// and his links for it stop; a spot a pastor takes stops being offered;
// a man added is told his position (NOT-1) and leaves its standby list;
// a spot opened is offered in tiers (CRC-4), or, after the deadline,
// isn't, and the day-of lead is told of every change.
func changePublished(ctx context.Context, tx *sql.Tx, s lineup.Service, e evening.Entry, actor string, now time.Time) (EveningEffect, error) {
	var ef EveningEffect
	c, err := lineup.PlanEvening(ctx, tx, s, e)
	if err != nil {
		return ef, err
	}
	ef.Change = c
	if ef.Late, err = pastDeadline(ctx, tx, s, now); err != nil {
		return ef, err
	}
	if ef.Late {
		lead, err := dayof.Lead(ctx, tx, s.ID)
		if err != nil && !errors.Is(err, dayof.ErrNoLead) {
			return ef, err
		}
		ef.Lead = lead.Name
	}
	if err := lineup.ApplyEvening(ctx, tx, c, actor); err != nil {
		return ef, err
	}
	var forLead []string
	for _, sc := range c.Spots {
		what, err := describeSpot(ctx, tx, sc, ef.Late)
		if err != nil {
			return ef, err
		}
		ef.Lines = append(ef.Lines, what.admin)
		forLead = append(forLead, what.lead)
		switch sc.Kind {
		case lineup.SpotDrop:
			if err := token.RevokeAssignment(ctx, tx, sc.AssignmentID, sc.From.ID, now); err != nil {
				return ef, err
			}
			if _, err := notice.EnqueueEveningDropped(ctx, tx, sc.AssignmentID, sc.From.ID, now); err != nil {
				return ef, err
			}
		case lineup.SpotTake:
			if err := offer.CloseFor(ctx, tx, sc.AssignmentID, "taken by a pastor", now); err != nil {
				return ef, err
			}
		case lineup.SpotAdd:
			if err := placed(ctx, tx, s, sc.AssignmentID, sc.To.ID, now); err != nil {
				return ef, err
			}
		case lineup.SpotOpen:
			if ef.Late {
				continue
			}
			if _, err := offer.Open(ctx, tx, sc.AssignmentID, 0, now, false); err != nil && !errors.Is(err, offer.ErrClosed) {
				return ef, err
			}
		}
	}
	if ef.Late {
		if _, err := notice.EnqueueEveningChanged(ctx, tx, s.ID, forLead, now); err != nil {
			return ef, err
		}
	}
	return ef, nil
}

// placed tells a man the administrator has put in a position his
// position (NOT-1), and takes him off the service's standby list, as a
// claim would.
func placed(ctx context.Context, tx *sql.Tx, s lineup.Service, assignmentID, officerID int64, now time.Time) error {
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return err
	}
	if err := standby.Withdraw(ctx, tx, s.ID, officerID); err != nil && !errors.Is(err, standby.ErrNotOnList) {
		return err
	}
	_, err = notice.EnqueuePlaced(ctx, tx, a, now)
	return err
}

// spotWords is one change in words: for the administrator, who sees who
// is told, and for the day-of lead (names only, ACC-7).
type spotWords struct{ admin, lead string }

func describeSpot(ctx context.Context, tx *sql.Tx, sc lineup.SpotChange, late bool) (spotWords, error) {
	p, err := roster.PositionByCode(ctx, tx, sc.Code)
	if err != nil {
		return spotWords{}, err
	}
	at := fmt.Sprintf("%s (%s): ", p.Name(), sc.Code)
	var w spotWords
	switch sc.Kind {
	case lineup.SpotMove:
		w.admin = sc.To.Name + " moves here."
		w.lead = w.admin
	case lineup.SpotTake:
		w.admin = sc.To.Name + " serves. It was open, so it is no longer offered."
		w.lead = sc.To.Name + " serves in the open position."
	case lineup.SpotDrop:
		keeps := ""
		if !sc.From.TE && inRotation(ctx, tx, sc.From.ID) {
			keeps = " He keeps his place in the rotation."
		}
		w.admin = fmt.Sprintf("%s serves. %s is no longer needed and is emailed to say so.%s", sc.To.Name, sc.From.Name, keeps)
		w.lead = fmt.Sprintf("%s serves; %s is no longer needed.", sc.To.Name, sc.From.Name)
	case lineup.SpotAdd:
		w.admin = sc.To.Name + ", next in the rotation, is added and emailed his position to confirm."
		w.lead = sc.To.Name + " is added from the rotation (not yet confirmed)."
	case lineup.SpotOpen:
		w.lead = "open: no elder could be picked from the rotation."
		w.admin = "No elder can be picked from the rotation, so it opens and is offered to standby, then to elders."
		if late {
			w.admin = "No elder can be picked from the rotation, so it opens. The lineup is frozen, so it isn't offered to anyone."
		}
	}
	return spotWords{at + w.admin, at + w.lead}, nil
}

// inRotation reports whether an officer is an RE, so in the rotation.
func inRotation(ctx context.Context, tx *sql.Tx, officerID int64) bool {
	var office string
	tx.QueryRowContext(ctx, `SELECT office FROM officers WHERE id = ?`, officerID).Scan(&office)
	return office == "RE"
}

// PlaceEveningDeacon puts an active deacon in an open position of a
// published evening lineup by the administrator's override (EVE-12,
// CRC-4), inside the caller's transaction. Its offers stop, and he gets
// his position, guide, and confirm and release links (NOT-1). After the
// deadline the day-of lead is told too. The rotation order is unchanged.
// It returns the change in words. Errors are lineup's (ErrFilled,
// ErrNotDeacon, …), unavail.ErrUnavailable, or ErrEveningStarted.
func PlaceEveningDeacon(ctx context.Context, tx *sql.Tx, assignmentID, officerID int64, actor string, now time.Time) (lineup.Assignment, string, error) {
	a, err := lineup.GetAssignment(ctx, tx, assignmentID)
	if err != nil {
		return a, "", err
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return a, "", err
	}
	if started, err := hasStarted(s, now); err != nil || started {
		if err == nil {
			err = ErrEveningStarted
		}
		return a, "", err
	}
	if a, err = lineup.PlaceDeacon(ctx, tx, assignmentID, officerID, actor); err != nil {
		return a, "", err
	}
	if err := offer.CloseFor(ctx, tx, a.ID, "a deacon placed by the administrator", now); err != nil {
		return a, "", err
	}
	if err := placed(ctx, tx, s, a.ID, officerID, now); err != nil {
		return a, "", err
	}
	line := fmt.Sprintf("%s (%s): %s is placed (not yet confirmed).", a.Position.Name(), a.Position.Code, a.Name)
	late, err := pastDeadline(ctx, tx, s, now)
	if err != nil || !late {
		return a, line, err
	}
	_, err = notice.EnqueueEveningChanged(ctx, tx, s.ID, []string{line}, now)
	return a, line, err
}
