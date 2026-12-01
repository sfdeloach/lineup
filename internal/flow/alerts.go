package flow

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/settings"
)

// maxNamed is how many failed messages an alert names; the rest are
// counted.
const maxNamed = 10

// alertFailedSends raises one alert for the messages that have failed
// for good since the last sweep (NOT-9): after every retry, unrenderable,
// or interrupted mid-send. It names each recipient and what the message
// was about, never an address or the error, which may hold one (ACC-7).
func alertFailedSends(ctx context.Context, d *sql.DB, now time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	its, err := outbox.FailedUnalerted(ctx, tx)
	if err != nil || len(its) == 0 {
		return err
	}
	var named []string
	var ids []int64
	for _, it := range its {
		ids = append(ids, it.ID)
		if len(named) == maxNamed {
			continue
		}
		who := "someone no longer listed"
		if p, err := person.Lookup(ctx, tx, it.To); err == nil {
			who = p.Name
		}
		what := notice.What(it.Kind)
		if day := notice.ServiceDate(ctx, tx, it); day != "" {
			what += ", " + day
		}
		named = append(named, fmt.Sprintf("%s (%s)", who, what))
	}
	msg := fmt.Sprintf("%d %s could not be sent: %s", len(its), plural(len(its), "email", "emails"), strings.Join(named, "; "))
	if more := len(its) - len(named); more > 0 {
		msg += fmt.Sprintf("; and %d more", more)
	}
	msg += ". Check the mail settings, and tell anyone who needs to know another way."
	key := fmt.Sprintf("%s:%d-%d", alert.SendFailed, ids[0], ids[len(ids)-1])
	if _, err := alert.Raise(ctx, tx, key, alert.SendFailed, msg, now); err != nil {
		return err
	}
	if err := outbox.MarkAlerted(ctx, tx, ids, now); err != nil {
		return err
	}
	return tx.Commit()
}

// alertDigest emails each administrator, once a day at alert_digest_at,
// the open alerts raised before then that no alert email has listed
// (NFR-10). Alerts raised later wait for the next day's. A day with
// none sends nothing. If Lineup was down at that time, it goes once it
// is back.
func alertDigest(ctx context.Context, d *sql.DB, now time.Time) error {
	set, err := settings.Load(ctx, d)
	if err != nil {
		return err
	}
	local := now.In(lineup.Zone)
	at := time.Date(local.Year(), local.Month(), local.Day(), set.DigestAt.Hour, set.DigestAt.Minute, 0, 0, lineup.Zone)
	if now.Before(at) {
		return nil
	}
	date := local.Format(lineup.DateLayout)
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sent int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE kind = ? AND send_key LIKE ?`,
		notice.KindAlertDigest, notice.KindAlertDigest+":"+date+":%").Scan(&sent); err != nil {
		return err
	}
	if sent > 0 {
		return nil
	}
	as, err := alert.Unemailed(ctx, tx)
	if err != nil {
		return err
	}
	var ids []int64
	for _, a := range as {
		if a.CreatedAt.Before(at) {
			ids = append(ids, a.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := notice.EnqueueAlertDigests(ctx, tx, date, ids, now); err != nil {
		return err
	}
	if err := alert.MarkEmailed(ctx, tx, ids, now); err != nil {
		return err
	}
	return tx.Commit()
}
