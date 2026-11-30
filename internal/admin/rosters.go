package admin

import (
	"context"
	"database/sql"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/roster"
)

// SaveTeamRoster stores a team's base roster as the administrator set
// it (OFF-5), with one audit entry listing the places changed (ACC-8).
// Problems are a *check.Error keyed by slot field. Lineups already
// generated are left as they are (GEN-1); RebuildDrafts rebuilds drafts.
func SaveTeamRoster(ctx context.Context, d *sql.DB, a Actor, team string, want map[roster.Slot]int64, now time.Time) ([]roster.Change, error) {
	var cs []roster.Change
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if cs, err = roster.SaveTeam(ctx, tx, team, want); err != nil || len(cs) == 0 {
			return err
		}
		fs := make([]audit.Field, len(cs))
		for i, c := range cs {
			fs[i] = audit.Field{Name: c.Place, Old: c.Old, New: c.New}
		}
		return a.record(ctx, tx, audit.Roster, 0, "Team "+team+" base roster", "save", audit.Diff(fs...), now)
	})
	return cs, err
}

// SaveHomes stores the REs' home positions (OFF-5), with one audit entry
// per RE changed (ACC-8).
func SaveHomes(ctx context.Context, d *sql.DB, a Actor, want map[int64]string, now time.Time) ([]roster.HomeChange, error) {
	var cs []roster.HomeChange
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if cs, err = roster.SaveHomes(ctx, tx, want); err != nil {
			return err
		}
		for _, c := range cs {
			if err := a.record(ctx, tx, audit.Roster, c.OfficerID, c.Name, "set home position",
				audit.Diff(audit.Field{Name: "home", Old: c.Old, New: c.New}), now); err != nil {
				return err
			}
		}
		return nil
	})
	return cs, err
}

// Drafts lists the morning draft lineups not yet started, which a
// roster change doesn't reach until they are rebuilt (GEN-1).
func Drafts(ctx context.Context, d *sql.DB, now time.Time) ([]lineup.Service, error) {
	return lineup.Drafts(ctx, d, now.In(lineup.Zone).Format(lineup.DateLayout))
}

// RebuildDrafts builds every morning draft lineup again from the base
// rosters as they now stand (GEN-1). Nobody has been told of a draft, so
// nothing is sent; the change is kept with each lineup (ACC-8). It
// returns the services rebuilt.
func RebuildDrafts(ctx context.Context, d *sql.DB, a Actor, now time.Time) ([]lineup.Service, error) {
	var ss []lineup.Service
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if ss, err = lineup.Drafts(ctx, tx, now.In(lineup.Zone).Format(lineup.DateLayout)); err != nil {
			return err
		}
		for _, s := range ss {
			if err := lineup.RebuildDraft(ctx, tx, s.ID, a.By); err != nil {
				return err
			}
		}
		return nil
	})
	return ss, err
}
