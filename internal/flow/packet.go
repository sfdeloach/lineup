package flow

import (
	"context"
	"database/sql"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
)

// packetEvery is how often the fallback packet is sent at least (NFR-13).
const packetEvery = 7 * 24 * time.Hour

// queuePacket queues the fallback packet to the packet mailbox (NFR-13),
// once per key. With no mailbox set, the administrator is alerted
// instead, at most once a day, until one is.
func queuePacket(ctx context.Context, q outbox.Querier, reason, key string, now time.Time) error {
	n, err := notice.EnqueuePacket(ctx, q, reason, key, now)
	if err != nil || n > 0 {
		return err
	}
	_, err = alert.Raise(ctx, q, "packet:none:"+now.In(lineup.Zone).Format(lineup.DateLayout), alert.Packet,
		"The fallback packet wasn't sent: no mailbox receives it. On the Roles screen, choose the church's restricted mailbox under Fallback packet mailbox.", now)
	return err
}

// packetWeekly sends the fallback packet when none has been queued for a
// week (NFR-13). Packets sent on publishing or freezing count, so it
// goes at least weekly, and more often while lineups change.
func packetWeekly(ctx context.Context, d *sql.DB, now time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// next_attempt_at is when it was queued (retries move it on by
	// minutes at most), on the scheduler's clock.
	var last sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT max(next_attempt_at) FROM outbox WHERE kind = ?`, notice.KindPacket).Scan(&last); err != nil {
		return err
	}
	if last.Valid {
		t, err := time.Parse(stamp, last.String)
		if err != nil {
			return err
		}
		if now.Sub(t) < packetEvery {
			return nil
		}
	}
	if err := queuePacket(ctx, tx, notice.PacketWeekly, now.In(lineup.Zone).Format(lineup.DateLayout), now); err != nil {
		return err
	}
	return tx.Commit()
}
