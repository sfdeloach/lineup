package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/offer"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/standby"
	"github.com/sfdeloach/lineup/internal/token"
)

// Adopt takes services made by hand from the command line on an
// occasion's date and format as that occasion's, so a calendar change
// reaches them. It returns how many it took.
func Adopt(ctx context.Context, tx *sql.Tx, o calendar.Occasion) (int64, error) {
	res, err := tx.ExecContext(ctx, `UPDATE services SET occasion = ?
		WHERE date = ? AND format = ? AND occasion IS NULL AND status <> 'cancelled'`, o.Key, o.Date, o.Format)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Prepare is the scheduler's hook that generates upcoming lineups from
// the calendar before jobs are planned (Generate).
func Prepare(d *sql.DB) func(ctx context.Context, now time.Time) error {
	return func(ctx context.Context, now time.Time) error {
		_, err := Generate(ctx, d, now)
		return err
	}
}

// Generate makes the draft lineups for every calendar occasion from
// today to generate_days ahead that has none yet, each from the base
// roster as it stands (GEN-1, CAL-1, CAL-3), or for an evening occasion
// from the preacher and TEs entered and the rotation order (EVE-2,
// EVE-3). Lineups are made this late so a roster change applies to every
// service not yet generated. It returns the services made.
func Generate(ctx context.Context, d *sql.DB, now time.Time) ([]lineup.Service, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	set, err := settings.Load(ctx, tx)
	if err != nil {
		return nil, err
	}
	local := now.In(lineup.Zone)
	from := local.Format(lineup.DateLayout)
	to := local.AddDate(0, 0, set.GenerateDays).Format(lineup.DateLayout)
	os, err := calendar.Effective(ctx, tx, set.Calendar, from, to)
	if err != nil {
		return nil, err
	}
	var made []lineup.Service
	for _, o := range os {
		ss, err := generateOccasion(ctx, tx, o, now)
		if err != nil {
			return nil, err
		}
		made = append(made, ss...)
	}
	return made, tx.Commit()
}

// generateOccasion makes one occasion's lineups if it should have them
// and has none. Services made by hand from the command line on that date
// are taken as the occasion's. A clash with another occasion's services
// is left as it is and alerted once.
func generateOccasion(ctx context.Context, tx *sql.Tx, o calendar.Occasion, now time.Time) ([]lineup.Service, error) {
	if !o.Generated() {
		return nil, nil
	}
	have, err := lineup.ForOccasion(ctx, tx, o.Key)
	if err != nil || len(have) > 0 {
		return nil, err
	}
	if n, err := Adopt(ctx, tx, o); err != nil || n > 0 {
		return nil, err
	}
	date, err := lineup.ParseDate(o.Date)
	if err != nil {
		return nil, err
	}
	starts, err := time.ParseInLocation(lineup.DateLayout+" "+lineup.TimeLayout, o.Date+" "+o.Times[0], lineup.Zone)
	if err != nil {
		return nil, err
	}
	if !now.Before(starts) {
		return nil, nil // started already; nothing to serve
	}
	if o.Format == calendar.Evening {
		ss, err := generateEvening(ctx, tx, o, date, now)
		if err != nil {
			return nil, err
		}
		return ss, stampCreated(ctx, tx, ss, now)
	}
	ss, err := lineup.GenerateMorningTx(ctx, tx, date, o.Times, o.Key)
	if errors.Is(err, lineup.ErrServiceExists) {
		_, err = alert.Raise(ctx, tx, "generate:"+o.Key+":"+o.Date, alert.Generate,
			fmt.Sprintf("%s, %s: its lineup wasn't generated because another morning service is already on that date. Change one of them on the calendar.",
				o.Name(), date.Format("Monday, January 2, 2006")), now)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return ss, stampCreated(ctx, tx, ss, now)
}

// stampCreated records services as made now by the scheduler's clock,
// so a job already due when the service appears isn't reported as
// running late.
func stampCreated(ctx context.Context, tx *sql.Tx, ss []lineup.Service, now time.Time) error {
	at := now.UTC().Format("2006-01-02T15:04:05Z")
	for i := range ss {
		if _, err := tx.ExecContext(ctx, `UPDATE services SET created_at = ? WHERE id = ?`, at, ss[i].ID); err != nil {
			return err
		}
		ss[i].CreatedAt = at
	}
	return nil
}

var (
	// ErrStarted is returned when changing a service, or its lineup, once
	// it has started.
	ErrStarted = errors.New("flow: the service has started")
	// ErrNotPublished is returned when cancelling a service that isn't
	// published, or marking a man confirmed in its lineup.
	ErrNotPublished = errors.New("flow: service is not published")
)

// CancelService cancels a published service (CAL-5): every position is
// marked cancelled, each man serving or on standby is told, once, that it
// was cancelled or moved to movedTo (YYYY-MM-DD, "" when cancelled), its
// links stop working, its open positions stop being offered and its
// scheduled jobs are skipped. It returns the number of men told.
func CancelService(ctx context.Context, tx *sql.Tx, serviceID int64, movedTo, actor string, now time.Time) (int, error) {
	s, err := lineup.GetService(ctx, tx, serviceID)
	if err != nil {
		return 0, err
	}
	if s.Status != lineup.Published {
		return 0, fmt.Errorf("%w: service %d is %s", ErrNotPublished, s.ID, s.Status)
	}
	if started, err := hasStarted(s, now); err != nil || started {
		return 0, errors.Join(err, fmt.Errorf("%w: service %d", ErrStarted, s.ID))
	}
	as, err := lineup.Assignments(ctx, tx, s.ID)
	if err != nil {
		return 0, err
	}
	on, err := standby.List(ctx, tx, s.ID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE services SET status = 'cancelled' WHERE id = ?`, s.ID); err != nil {
		return 0, err
	}
	if err := lineup.CancelAssignments(ctx, tx, s.ID, actor); err != nil {
		return 0, err
	}
	note := "service cancelled"
	if movedTo != "" {
		note = "service moved to " + movedTo
	}
	if _, err := offer.Close(ctx, tx, s.ID, note, now); err != nil {
		return 0, err
	}
	if _, err := token.RevokeService(ctx, tx, s.ID, now); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'skipped', note = ?
		WHERE service_id = ? AND status = 'pending'`, note, s.ID); err != nil {
		return 0, err
	}
	told := map[int64]bool{}
	tell := func(assignmentID, officerID int64) error {
		if told[officerID] {
			return nil
		}
		told[officerID] = true
		_, err := notice.EnqueueCancelled(ctx, tx, s.ID, assignmentID, officerID, movedTo, now)
		return err
	}
	for _, a := range as {
		if a.OfficerID != 0 && (a.State == lineup.Assigned || a.State == lineup.Confirmed) {
			if err := tell(a.ID, a.OfficerID); err != nil {
				return 0, err
			}
		}
	}
	for _, e := range on {
		if err := tell(0, e.Officer.ID); err != nil {
			return 0, err
		}
	}
	return len(told), nil
}

func hasStarted(s lineup.Service, now time.Time) (bool, error) {
	starts, err := s.StartsAt()
	if err != nil {
		return false, err
	}
	return !now.Before(starts), nil
}

// Impact is what bringing an occasion's services into line with the
// calendar does (Reconcile).
type Impact struct {
	Drafts    []lineup.Service // draft lineups deleted, to be generated again
	Published []lineup.Service // published lineups cancelled (CAL-5)
	Men       int              // men serving or on standby in those, who are told
	MovedTo   string           // the occasion's new date, "" if it no longer has services
	Started   bool             // a service has started: the change is refused
}

// None reports whether the change leaves every service as it is.
func (im Impact) None() bool { return len(im.Drafts) == 0 && len(im.Published) == 0 }

// ImpactOf works out what Reconcile would do for an occasion, as the
// calendar now stands in tx, without changing anything.
func ImpactOf(ctx context.Context, tx *sql.Tx, key string, now time.Time) (Impact, error) {
	var im Impact
	set, err := settings.Load(ctx, tx)
	if err != nil {
		return im, err
	}
	o, err := calendar.Find(ctx, tx, set.Calendar, key)
	wanted := err == nil && o.Generated()
	if err != nil && !errors.Is(err, calendar.ErrNotFound) {
		return im, err
	}
	have, err := lineup.ForOccasion(ctx, tx, key)
	if err != nil {
		return im, err
	}
	if wanted && matches(have, o) {
		return im, nil
	}
	if wanted {
		im.MovedTo = o.Date
	}
	men := map[int64]bool{}
	for _, s := range have {
		started, err := hasStarted(s, now)
		if err != nil {
			return im, err
		}
		im.Started = im.Started || started
		if s.Status != lineup.Published {
			im.Drafts = append(im.Drafts, s)
			continue
		}
		im.Published = append(im.Published, s)
		rows, err := tx.QueryContext(ctx, `
			SELECT officer_id FROM assignments WHERE service_id = ?1 AND state IN ('assigned', 'confirmed')
			UNION SELECT officer_id FROM standby WHERE service_id = ?1`, s.ID)
		if err != nil {
			return im, err
		}
		ids, err := scanIDs(rows)
		if err != nil {
			return im, err
		}
		for _, id := range ids {
			men[id] = true
		}
	}
	im.Men = len(men)
	return im, nil
}

// matches reports whether an occasion's services are as the calendar
// has it: one per start time, on its date.
func matches(have []lineup.Service, o calendar.Occasion) bool {
	if len(have) != len(o.Times) {
		return false
	}
	for i, s := range have {
		if s.Date != o.Date || s.Format != o.Format || s.StartTime != o.Times[i] || s.ServiceNo != i+1 {
			return false
		}
	}
	return true
}

// Reconcile brings an occasion's services into line with the calendar
// after a change to it (CAL-3, CAL-5). Draft lineups no longer right are
// deleted; nobody has been told of them. Published ones are cancelled,
// and their men told of the move or cancellation. If the occasion still
// falls within generate_days, its lineups are generated afresh at once,
// from the base roster for its new date's month (CAL-6). A service that
// has started can't be changed (ErrStarted).
func Reconcile(ctx context.Context, tx *sql.Tx, key, actor string, now time.Time) (Impact, error) {
	im, err := ImpactOf(ctx, tx, key, now)
	if err != nil {
		return im, err
	}
	if im.Started {
		return im, ErrStarted
	}
	for _, s := range im.Drafts {
		if _, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ? AND status = 'draft'`, s.ID); err != nil {
			return im, err
		}
	}
	for _, s := range im.Published {
		if _, err := CancelService(ctx, tx, s.ID, im.MovedTo, actor, now); err != nil {
			return im, err
		}
	}
	set, err := settings.Load(ctx, tx)
	if err != nil {
		return im, err
	}
	o, err := calendar.Find(ctx, tx, set.Calendar, key)
	if errors.Is(err, calendar.ErrNotFound) {
		return im, nil
	}
	if err != nil {
		return im, err
	}
	local := now.In(lineup.Zone)
	if o.Date > local.AddDate(0, 0, set.GenerateDays).Format(lineup.DateLayout) {
		return im, nil
	}
	_, err = generateOccasion(ctx, tx, o, now)
	return im, err
}
