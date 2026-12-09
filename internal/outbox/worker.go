package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Worker delivers queued items.
//
// Each item is rendered and marked "sending" in one transaction, then
// sent, then marked "sent" with the provider's message ID. A send that
// fails is retried with backoff up to MaxAttempts, then marked failed.
// An item left "sending" by a crash is never resent automatically, since
// it may already have gone out (NFR-7); Recover marks it failed so the
// administrator is alerted (NOT-9; see flow.Sweep).
type Worker struct {
	DB       *sql.DB
	Renderer Renderer
	Senders  map[string]Sender // by channel
	Now      func() time.Time  // defaults to time.Now
	// Hold, when set and returning true, pauses delivery: nothing is
	// claimed or sent, and queued items wait (NFR-9), except items of
	// the kinds in Unheld.
	Hold func(ctx context.Context) (bool, error)
	// Unheld lists kinds sent even while held, such as sign-in links:
	// asked for in the moment, with no lineup news (NFR-9, ACC-4).
	Unheld      []string
	MaxAttempts int           // defaults to 5
	Backoff     time.Duration // first retry delay, doubling; defaults to 1 minute
	Log         *slog.Logger  // defaults to slog.Default()
}

// Stats counts what one run did. Held is true when delivery was paused.
type Stats struct {
	Sent, Skipped, Retried, Failed int
	Held                           bool
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

// Run recovers interrupted sends, then delivers due items every interval
// until ctx is done.
func (w *Worker) Run(ctx context.Context, interval time.Duration) error {
	if err := w.Recover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // stopped before it began: not a failure
		}
		return err
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.log().Error("outbox run failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Recover marks items interrupted mid-send as failed, without resending.
func (w *Worker) Recover(ctx context.Context) error {
	res, err := w.DB.ExecContext(ctx, `
		UPDATE outbox SET status = 'failed', last_error = 'interrupted while sending; delivery unknown'
		WHERE status = 'sending'`)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		w.log().Warn("outbox: interrupted sends marked failed", "count", n)
	}
	return nil
}

// RunOnce delivers every item that is due now, unless delivery is held.
func (w *Worker) RunOnce(ctx context.Context) (Stats, error) {
	var st Stats
	if w.Hold != nil {
		held, err := w.Hold(ctx)
		if err != nil {
			return st, err
		}
		if held {
			st.Held = true
			if len(w.Unheld) == 0 {
				return st, nil
			}
		}
	}
	for {
		done, err := w.one(ctx, &st)
		if err != nil || done {
			return st, err
		}
	}
}

// one handles the next due item. done is true when none is due.
func (w *Worker) one(ctx context.Context, st *Stats) (done bool, err error) {
	now := w.now().UTC()
	it, msg, err := w.claim(ctx, now, st, st.Held)
	if err != nil || it == nil {
		return it == nil && err == nil, err
	}
	if msg == nil {
		return false, nil // skipped or failed to render; already recorded
	}

	sender, ok := w.Senders[it.Channel]
	var id string
	if !ok {
		err = fmt.Errorf("no sender for channel %q", it.Channel)
	} else {
		id, err = sender.Send(ctx, *msg)
	}
	if err == nil {
		st.Sent++
		w.log().Info("outbox: sent", "id", it.ID, "kind", it.Kind)
		_, err = w.DB.ExecContext(ctx, `
			UPDATE outbox SET status = 'sent', provider_message_id = ?, sent_at = ?, last_error = NULL
			WHERE id = ?`, id, w.now().UTC().Format(stamp), it.ID)
		return false, err
	}

	max := w.MaxAttempts
	if max <= 0 {
		max = 5
	}
	if it.Attempts+1 >= max {
		st.Failed++
		w.log().Error("outbox: send failed", "id", it.ID, "kind", it.Kind, "attempts", it.Attempts+1, "err", err)
		_, err = w.DB.ExecContext(ctx,
			`UPDATE outbox SET status = 'failed', last_error = ? WHERE id = ?`, err.Error(), it.ID)
		return false, err
	}
	backoff := w.Backoff
	if backoff <= 0 {
		backoff = time.Minute
	}
	next := now.Add(backoff << it.Attempts)
	st.Retried++
	w.log().Warn("outbox: send failed, will retry", "id", it.ID, "kind", it.Kind, "next", next, "err", err)
	_, err = w.DB.ExecContext(ctx, `
		UPDATE outbox SET status = 'queued', last_error = ?, next_attempt_at = ? WHERE id = ?`,
		err.Error(), next.Format(stamp), it.ID)
	return false, err
}

// claim picks the next due item, renders it and marks it sending, all in
// one transaction. It returns a nil item when nothing is due, and a nil
// message when the item was skipped or couldn't be rendered.
func (w *Worker) claim(ctx context.Context, now time.Time, st *Stats, held bool) (*Item, *Message, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	where, args := ` WHERE status = 'queued' AND next_attempt_at <= ?`, []any{now.Format(stamp)}
	if held {
		where += ` AND kind IN (?` + strings.Repeat(`, ?`, len(w.Unheld)-1) + `)`
		for _, k := range w.Unheld {
			args = append(args, k)
		}
	}
	it, err := scanItem(tx.QueryRowContext(ctx, itemCols+where+` ORDER BY id LIMIT 1`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}

	msg, rerr := w.Renderer.Render(ctx, tx, it)
	if rerr != nil {
		// Discard anything the renderer wrote, then record the outcome.
		tx.Rollback()
		status := Failed
		if errors.Is(rerr, ErrSkip) {
			status = Skipped
			st.Skipped++
			w.log().Info("outbox: skipped", "id", it.ID, "kind", it.Kind, "reason", rerr)
		} else if errors.Is(rerr, ErrStopped) {
			st.Failed++
			w.log().Warn("outbox: email stopped", "id", it.ID, "kind", it.Kind)
		} else {
			st.Failed++
			w.log().Error("outbox: render failed", "id", it.ID, "kind", it.Kind, "err", rerr)
		}
		_, err := w.DB.ExecContext(ctx,
			`UPDATE outbox SET status = ?, last_error = ? WHERE id = ? AND status = 'queued'`,
			status, rerr.Error(), it.ID)
		return &it, nil, err
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE outbox SET status = 'sending', attempts = attempts + 1 WHERE id = ? AND status = 'queued'`, it.ID)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil, fmt.Errorf("outbox: item %d changed while claiming", it.ID)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &it, &msg, nil
}
