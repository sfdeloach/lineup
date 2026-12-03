package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/mail"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

// stubRenderer renders every item to a fixed message, or fails as told.
type stubRenderer struct{ err error }

func (r stubRenderer) Render(ctx context.Context, tx *sql.Tx, it outbox.Item) (outbox.Message, error) {
	// Write something inside the transaction, to check that a failed
	// render leaves nothing behind.
	// (status 'skipped', so the worker never picks the marker row up).
	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox (send_key, channel, kind, officer_id, status, next_attempt_at)
		VALUES (?, 'email', 'side-effect', ?, 'skipped', '2000-01-01T00:00:00Z')`, fmt.Sprintf("side:%d:%d", it.ID, it.Attempts), it.To.ID); err != nil {
		return outbox.Message{}, err
	}
	if r.err != nil {
		return outbox.Message{}, r.err
	}
	return outbox.Message{To: mail.Address{Address: "elder.able@example.org"}, Subject: it.SendKey, Text: "hi"}, nil
}

// fakeSender records messages and fails while fail > 0.
type fakeSender struct {
	mu   sync.Mutex
	sent []outbox.Message
	fail int
}

func (s *fakeSender) Send(_ context.Context, m outbox.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		return "", errors.New("connection refused")
	}
	s.sent = append(s.sent, m)
	return fmt.Sprintf("<%d@example.org>", len(s.sent)), nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type wfx struct {
	d      *sql.DB
	w      *outbox.Worker
	sender *fakeSender
	clock  *clock
	ableID int64
}

func newWorker(t *testing.T, r outbox.Renderer) wfx {
	t.Helper()
	d := dbtest.Seeded(t)
	o, err := officer.ByName(context.Background(), d, "Elder Able")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSender{}
	c := &clock{now}
	w := &outbox.Worker{DB: d, Renderer: r, Senders: map[string]outbox.Sender{outbox.Email: s},
		Now: c.now, MaxAttempts: 3, Backoff: time.Minute,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return wfx{d, w, s, c, o.ID}
}

func (f wfx) enqueue(t *testing.T, key string) {
	t.Helper()
	if _, err := outbox.Enqueue(context.Background(), f.d,
		outbox.Item{SendKey: key, Kind: "test", To: person.OfficerRef(f.ableID)}, f.clock.t); err != nil {
		t.Fatal(err)
	}
}

func (f wfx) item(t *testing.T, key string) outbox.Item {
	t.Helper()
	its, _ := outbox.List(context.Background(), f.d)
	for _, it := range its {
		if it.SendKey == key {
			return it
		}
	}
	t.Fatalf("no item %s", key)
	return outbox.Item{}
}

func (f wfx) run(t *testing.T) outbox.Stats {
	t.Helper()
	st, err := f.w.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// NOT-13, NFR-7: each item is sent once, and its message ID recorded.
func TestWorkerSendsOnce(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.enqueue(t, "a")
	f.enqueue(t, "b")
	if st := f.run(t); st.Sent != 2 {
		t.Errorf("stats %+v, want 2 sent", st)
	}
	if st := f.run(t); st != (outbox.Stats{}) {
		t.Errorf("second run %+v, want nothing", st)
	}
	if len(f.sender.sent) != 2 {
		t.Errorf("sender got %d messages, want 2", len(f.sender.sent))
	}
	it := f.item(t, "a")
	if it.Status != outbox.Sent || it.ProviderMessageID != "<1@example.org>" || it.Attempts != 1 {
		t.Errorf("item %+v", it)
	}
}

// A skipped notice is recorded and not sent; nothing the renderer wrote
// is kept.
func TestWorkerSkips(t *testing.T) {
	f := newWorker(t, stubRenderer{err: fmt.Errorf("%w: released", outbox.ErrSkip)})
	f.enqueue(t, "a")
	if st := f.run(t); st.Skipped != 1 || st.Sent != 0 {
		t.Errorf("stats %+v", st)
	}
	it := f.item(t, "a")
	if it.Status != outbox.Skipped || it.LastError == "" {
		t.Errorf("item %+v", it)
	}
	if its, _ := outbox.List(context.Background(), f.d); len(its) != 1 {
		t.Errorf("%d outbox rows, want 1 (renderer's write rolled back)", len(its))
	}
	if len(f.sender.sent) != 0 {
		t.Error("skipped item was sent")
	}
}

func TestWorkerRenderErrorFails(t *testing.T) {
	f := newWorker(t, stubRenderer{err: errors.New("template broken")})
	f.enqueue(t, "a")
	if st := f.run(t); st.Failed != 1 {
		t.Errorf("stats %+v", st)
	}
	if it := f.item(t, "a"); it.Status != outbox.Failed || it.LastError != "template broken" {
		t.Errorf("item %+v", it)
	}
}

// A failed send is retried after a backoff, then given up after
// MaxAttempts.
func TestWorkerRetriesWithBackoff(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.sender.fail = 1
	f.enqueue(t, "a")

	if st := f.run(t); st.Retried != 1 {
		t.Fatalf("stats %+v, want 1 retried", st)
	}
	if it := f.item(t, "a"); it.Status != outbox.Queued || it.Attempts != 1 || it.LastError != "connection refused" {
		t.Errorf("after failure: %+v", it)
	}
	if st := f.run(t); st != (outbox.Stats{}) {
		t.Errorf("before backoff: %+v, want nothing", st)
	}
	f.clock.t = f.clock.t.Add(time.Minute)
	if st := f.run(t); st.Sent != 1 {
		t.Errorf("after backoff: %+v, want 1 sent", st)
	}
	if it := f.item(t, "a"); it.Status != outbox.Sent || it.Attempts != 2 {
		t.Errorf("after retry: %+v", it)
	}
}

func TestWorkerGivesUp(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.sender.fail = 99
	f.enqueue(t, "a")
	for i := 0; i < 5; i++ {
		f.run(t)
		f.clock.t = f.clock.t.Add(time.Hour)
	}
	it := f.item(t, "a")
	if it.Status != outbox.Failed || it.Attempts != 3 {
		t.Errorf("item %+v, want failed after 3 attempts", it)
	}
}

// NFR-7: an item interrupted mid-send is never resent automatically.
func TestWorkerRecoverDoesNotResend(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.enqueue(t, "a")
	if _, err := f.d.Exec(`UPDATE outbox SET status = 'sending', attempts = 1 WHERE send_key = 'a'`); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	if it := f.item(t, "a"); it.Status != outbox.Failed {
		t.Errorf("item %+v, want failed", it)
	}
	if len(f.sender.sent) != 0 {
		t.Error("interrupted item was resent")
	}
}

func TestWorkerRunStopsWithContext(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.enqueue(t, "a")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.w.Run(ctx, 10*time.Millisecond) }()
	deadline := time.After(5 * time.Second)
	for {
		f.sender.mu.Lock()
		n := len(f.sender.sent)
		f.sender.mu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("Run did not send")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// lookupRenderer addresses each message to its recipient as stored,
// skipping inactive people, the way the notice Composer does.
type lookupRenderer struct{}

func (lookupRenderer) Render(ctx context.Context, tx *sql.Tx, it outbox.Item) (outbox.Message, error) {
	p, err := person.Lookup(ctx, tx, it.To)
	if err != nil {
		return outbox.Message{}, err
	}
	if !p.Active {
		return outbox.Message{}, outbox.ErrSkip
	}
	return outbox.Message{To: mail.Address{Name: p.Name, Address: p.Email}, Subject: it.Kind, Text: "hi"}, nil
}

// NOT-13, NOT-6, NOT-8: a staff member (an administrator or viewer) can
// be sent a notice like any officer, one recipient per message, and an
// inactive one is sent nothing.
func TestWorkerSendsToStaff(t *testing.T) {
	ctx := context.Background()
	f := newWorker(t, lookupRenderer{})
	shaw, err := staff.Create(ctx, f.d, staff.Staff{Name: "Staff Shaw", Active: true, Email: "staff.shaw@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	tate, err := staff.Create(ctx, f.d, staff.Staff{Name: "Staff Tate", Active: false, Email: "staff.tate@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	for key, to := range map[string]person.Ref{
		"to-shaw": person.StaffRef(shaw.ID),
		"to-tate": person.StaffRef(tate.ID),
		"to-able": person.OfficerRef(f.ableID),
	} {
		if _, err := outbox.Enqueue(ctx, f.d, outbox.Item{SendKey: key, Kind: "test", To: to}, f.clock.t); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.item(t, "to-shaw").To; got != person.StaffRef(shaw.ID) {
		t.Errorf("stored recipient = %v", got)
	}
	if st := f.run(t); st.Sent != 2 || st.Skipped != 1 {
		t.Errorf("stats %+v, want 2 sent, 1 skipped", st)
	}
	var to []string
	for _, m := range f.sender.sent {
		to = append(to, m.To.Address)
	}
	slices.Sort(to)
	if !slices.Equal(to, []string{"elder.able@example.org", "staff.shaw@example.org"}) {
		t.Errorf("sent to %v", to)
	}
	if it := f.item(t, "to-tate"); it.Status != outbox.Skipped {
		t.Errorf("inactive staff item status = %s", it.Status)
	}
}

// NFR-9: while held, nothing is claimed or sent; queued items wait and
// go out once the hold is lifted.
func TestWorkerHold(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	held := true
	f.w.Hold = func(context.Context) (bool, error) { return held, nil }
	f.enqueue(t, "a")
	if st := f.run(t); !st.Held || st.Sent != 0 {
		t.Errorf("held run: %+v", st)
	}
	if it := f.item(t, "a"); it.Status != outbox.Queued || it.Attempts != 0 {
		t.Errorf("held item %+v", it)
	}
	held = false
	if st := f.run(t); st.Held || st.Sent != 1 {
		t.Errorf("after the hold: %+v", st)
	}

	f.w.Hold = func(context.Context) (bool, error) { return false, errors.New("db gone") }
	if _, err := f.w.RunOnce(context.Background()); err == nil {
		t.Error("a hold check error was ignored")
	}
}

// NFR-9, ACC-4: kinds in Unheld go out while held; the rest wait.
func TestWorkerUnheld(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	f.w.Hold = func(context.Context) (bool, error) { return true, nil }
	f.w.Unheld = []string{"sign-in"}
	f.enqueue(t, "news")
	if _, err := outbox.Enqueue(context.Background(), f.d, outbox.Item{SendKey: "link", Kind: "sign-in",
		To: person.OfficerRef(f.ableID)}, f.clock.t); err != nil {
		t.Fatal(err)
	}
	if st := f.run(t); !st.Held || st.Sent != 1 {
		t.Errorf("held run: %+v", st)
	}
	if it := f.item(t, "link"); it.Status != outbox.Sent {
		t.Errorf("sign-in item %s, want sent", it.Status)
	}
	if it := f.item(t, "news"); it.Status != outbox.Queued {
		t.Errorf("other item %s, want queued", it.Status)
	}
}

// A worker stopped before it begins returns cleanly, so serve shuts down
// without an error when cancelled at once.
func TestWorkerRunCancelledBeforeStart(t *testing.T) {
	f := newWorker(t, stubRenderer{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.w.Run(ctx, time.Minute); err != nil {
		t.Errorf("Run after cancel: %v, want nil", err)
	}
}
