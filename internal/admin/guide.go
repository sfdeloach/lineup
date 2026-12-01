package admin

import (
	"context"
	"database/sql"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/guide"
)

// SaveGuide stores the administrator's text for one guide part (GEN-9),
// with an audit entry that names the part but never holds its text
// (ACC-8). Problems with the text are a *check.Error. Saving the same
// text again changes and logs nothing.
func SaveGuide(ctx context.Context, d *sql.DB, a Actor, key, body string, now time.Time) (guide.Part, error) {
	var p guide.Part
	err := inTx(ctx, d, func(tx *sql.Tx) error {
		var changed bool
		var err error
		if p, changed, err = guide.Save(ctx, tx, key, body, a.By, now); err != nil || !changed {
			return err
		}
		return a.record(ctx, tx, audit.Guide, 0, guideSubject(p), "edit", "", now)
	})
	return p, err
}

// ResetGuide puts a guide part back to Lineup's default text, with an
// audit entry. Resetting a part that wasn't edited logs nothing.
func ResetGuide(ctx context.Context, d *sql.DB, a Actor, key string, now time.Time) error {
	return inTx(ctx, d, func(tx *sql.Tx) error {
		p, err := guide.Get(ctx, tx, key)
		if err != nil {
			return err
		}
		was, err := guide.Reset(ctx, tx, key)
		if err != nil || !was {
			return err
		}
		return a.record(ctx, tx, audit.Guide, 0, guideSubject(p), "reset to default", "", now)
	})
}

func guideSubject(p guide.Part) string {
	if p.Title == p.Key {
		return p.Title
	}
	return p.Title + " (" + p.Key + ")"
}
