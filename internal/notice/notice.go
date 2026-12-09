// Package notice composes the messages Lineup sends. A Notice is
// channel-independent; templates per notice and per channel turn it into
// a message (NOT-13). Email is the only channel for now.
package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/packet"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/token"
)

// Notice kinds.
const (
	KindAssigned = "assigned" // NOT-1: your position, confirm or release
	KindReminder = "reminder" // NOT-2: you haven't confirmed yet
	KindReleased = "released" // ACC-5: confirmation of your release

	// Standby; see standby.go.
	KindStandbyInvite = "standby-invite" // STB-1: a day's sign-up links
	KindStandbyJoined = "standby-joined" // STB-2: you're on standby; withdraw link

	// Release and claim; see offer.go.
	KindOffer   = "offer"        // CRC-3 to CRC-5, NOT-4: a position is open; claim link
	KindClaimed = "claimed"      // CRC-1: the position is yours, confirmed; release link
	KindLate    = "late-release" // CRC-7: to administrators and the day-of lead

	// About a whole day's services; see lineups.go.
	KindSummary   = "deadline-summary" // NOT-3: to administrators at the deadline
	KindPublished = "lineup-published" // NOT-11: to viewers when published
	KindFrozen    = "lineup-frozen"    // NOT-11: to viewers at the deadline

	// Moving or cancelling a published service (CAL-5).
	KindCancelled = "service-cancelled" // to each man assigned or on standby

	// Standing unavailability (OFF-8); see unavailable.go.
	KindUnavailable = "unavailable" // to the man: what being marked unavailable released
)

// Payload is what an outbox item for a notice carries: an assignment for
// a man's own notices, or a service date for a day's lineup.
type Payload struct {
	AssignmentID int64  `json:"assignment_id,omitempty"`
	ServiceID    int64  `json:"service_id,omitempty"`
	OpeningID    int64  `json:"opening_id,omitempty"`
	ReleasedBy   int64  `json:"released_by,omitempty"` // officer ID (CRC-7)
	Deactivated  bool   `json:"deactivated,omitempty"` // opened by deactivating him (OFF-3)
	Unavailable  bool   `json:"unavailable,omitempty"` // opened by marking him unavailable (OFF-8)
	Date         string `json:"date,omitempty"`        // YYYY-MM-DD
	MovedTo      string `json:"moved_to,omitempty"`    // YYYY-MM-DD (KindCancelled for a move)
	Standby      bool   `json:"standby,omitempty"`     // KindCancelled: he was on standby, not serving

	// KindUnavailable: the entry in words, the positions released and
	// the services whose standby lists he left.
	AwayDates    string  `json:"away_dates,omitempty"`
	AwayServices string  `json:"away_services,omitempty"`
	Released     []int64 `json:"released,omitempty"`     // assignment IDs
	LeftStandby  []int64 `json:"left_standby,omitempty"` // service IDs

	// KindEveningChanged: each change in words, names only (ACC-7).
	Changes []string `json:"changes,omitempty"`

	// KindAlertDigest: the alerts to list, if still open (NFR-10).
	AlertIDs []int64 `json:"alert_ids,omitempty"`

	// KindPacket: why it was sent (PacketWeekly, PacketPublish, PacketFreeze).
	Reason string `json:"reason,omitempty"`

	// KindSignIn: the requested link (auth.Payload).
	LinkID int64 `json:"link_id,omitempty"`
	// KindRecoveryUsed: how many recovery codes are left.
	Left int `json:"left,omitempty"`
}

// Notice is everything a message needs, independent of channel.
type Notice struct {
	Kind       string
	To         person.Person
	Service    lineup.Service
	StartsAt   time.Time
	Position   roster.Position
	ConfirmURL string
	ReleaseURL string
	ClaimURL   string
	GuideURL   string
	Deadline   time.Time // the confirmation deadline (reminder)

	ReleasedBy  string   // who released the position (KindLate)
	Deactivated bool     // KindLate: opened because he was deactivated (OFF-3)
	Unavailable bool     // KindLate: opened because he was marked unavailable (OFF-8)
	Standby     []string // the service's standby volunteers' names (KindLate)

	MovedTo   time.Time // KindCancelled: the new date, midnight local; zero when cancelled
	OnStandby bool      // KindCancelled: he was on standby, not in a position

	// KindUnavailable (OFF-8).
	AwayDates    string // e.g. "Sun Jan 3, 2027 to Sun Mar 28, 2027"
	AwayServices string // e.g. "1st service"
	Released     []Item // the positions he no longer holds
	LeftStandby  []Item // the services he is no longer on standby for

	// KindEveningDropped: he is an RE, so he keeps his rotation place (EVE-7).
	InRotation bool
	// KindEveningChanged: what the administrator changed (EVE-7, EVE-8, EVE-12).
	Changes []string

	// KindEveningMissing (GEN-5): when it will be held, and where to enter it.
	HoldAt   time.Time
	EnterURL string

	// LineupURL is the signed-in lineup page (Stage 7): the service's, in
	// the NOT-1 email; the list of lineups, in the standby invitation and
	// the viewers' published and frozen lineups (NOT-11).
	LineupURL string

	Signups     []Signup // standby sign-up links (KindStandbyInvite)
	WithdrawURL string   // KindStandbyJoined

	// KindAlertDigest (NFR-10): the open alerts, and where to see them.
	Alerts    []AlertLine
	AlertsURL string

	// For a day's lineup notices (lineups.go).
	Date    time.Time // the service date, midnight local
	Lineups []Lineup  // that day's services, in order

	// KindSignIn (ACC-4): the link and when it stops working.
	SignInURL   string
	LinkExpires time.Time
	// KindRecoveryUsed (ACC-6): recovery codes left.
	RecoveryLeft int

	// KindPacket (NFR-13): why it was sent, what it holds, and its files.
	Reason      string
	Packet      *packet.Packet
	Attachments []outbox.Attachment
}

// DeadlineWhen is e.g. "Friday, January 1, 5:00 pm".
func (n Notice) DeadlineWhen() string { return n.Deadline.Format("Monday, January 2, 3:04 pm") }

// When is the service date and time, e.g. "Sunday, January 3, 2027, 9:30 am".
func (n Notice) When() string { return n.StartsAt.Format("Monday, January 2, 2006, 3:04 pm") }

// ShortDate is e.g. "Sun Jan 3".
func (n Notice) ShortDate() string { return n.StartsAt.Format("Mon Jan 2") }

// ServiceName is e.g. "1st service" or "evening service".
func (n Notice) ServiceName() string {
	if n.Service.Format == "evening" {
		return "evening service"
	}
	switch n.Service.ServiceNo {
	case 1:
		return "1st service"
	case 2:
		return "2nd service"
	}
	return fmt.Sprintf("service %d", n.Service.ServiceNo)
}

// PositionName is e.g. "Lakeside 3" or "Lakeside transept".
func (n Notice) PositionName() string { return n.Position.Name() }

// Trays is e.g. "1 bread, 2 wine".
func (n Notice) Trays() string {
	return fmt.Sprintf("%d bread, %d wine", n.Position.Bread, n.Position.Wine)
}

// ChannelFor chooses how to reach a person. Email only for now; texting
// (NOT-5) would decide here.
func ChannelFor(person.Person) string { return outbox.Email }

// EnqueueAssigned queues the NOT-1 notice for an assignment's holder.
func EnqueueAssigned(ctx context.Context, q outbox.Querier, a lineup.Assignment, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindAssigned, fmt.Sprintf("assigned:%d:%d", a.ID, a.OfficerID), a.ID, a.OfficerID, now)
}

// EnqueuePlaced queues the NOT-1 notice for a man the administrator has
// just put in a position (EVE-8, EVE-12). The key is unique to this
// placement, so a man placed again in a position he once left is told
// again.
func EnqueuePlaced(ctx context.Context, q outbox.Querier, a lineup.Assignment, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindAssigned, fmt.Sprintf("assigned:%d:%d:%d", a.ID, a.OfficerID, now.UnixNano()), a.ID, a.OfficerID, now)
}

// EnqueueClaimed queues the confirmation that a man has claimed a
// position (CRC-1). claimID keeps the send key unique to this claim.
func EnqueueClaimed(ctx context.Context, q outbox.Querier, assignmentID, officerID, claimID int64, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindClaimed, fmt.Sprintf("claimed:%d:%d:%d", assignmentID, officerID, claimID), assignmentID, officerID, now)
}

// EnqueueClaimedFromLineup queues the CRC-1 confirmation for a claim
// made on the signed-in lineup page (CRC-9), which has no claim link.
// eventID, the claim's row in the position's history, keeps the send key
// unique to this claim: a man who claims, releases and claims again is
// told each time.
func EnqueueClaimedFromLineup(ctx context.Context, q outbox.Querier, assignmentID, officerID, eventID int64, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindClaimed, fmt.Sprintf("claimed:%d:%d:e%d", assignmentID, officerID, eventID), assignmentID, officerID, now)
}

// EnqueueReleased queues the confirmation of a release made with the
// token tokenID (one release per token, so one confirmation).
func EnqueueReleased(ctx context.Context, q outbox.Querier, assignmentID, officerID, tokenID int64, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindReleased, fmt.Sprintf("released:%d:%d:%d", assignmentID, officerID, tokenID), assignmentID, officerID, now)
}

// EnqueueReminder queues the NOT-2 reminder for an unconfirmed holder.
func EnqueueReminder(ctx context.Context, q outbox.Querier, a lineup.Assignment, now time.Time) (bool, error) {
	return enqueue(ctx, q, KindReminder, fmt.Sprintf("reminder:%d:%d", a.ID, a.OfficerID), a.ID, a.OfficerID, now)
}

func enqueue(ctx context.Context, q outbox.Querier, kind, key string, assignmentID, officerID int64, now time.Time) (bool, error) {
	to, err := person.Lookup(ctx, q, person.OfficerRef(officerID))
	if err != nil {
		return false, err
	}
	p, _ := json.Marshal(Payload{AssignmentID: assignmentID})
	return outbox.Enqueue(ctx, q, outbox.Item{
		SendKey: key, Channel: ChannelFor(to), Kind: kind, To: to.Ref, Payload: p,
	}, now)
}

// Composer renders queued notices at send time. It implements
// outbox.Renderer.
type Composer struct {
	BaseURL string           // e.g. "http://localhost:8080", no trailing slash
	Now     func() time.Time // defaults to time.Now
}

func (c Composer) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Render composes an item's notice and renders it for its channel. For
// an assignment notice it issues the confirm and release tokens, valid
// until the service starts. It returns outbox.ErrSkip when the notice no
// longer applies.
func (c Composer) Render(ctx context.Context, tx *sql.Tx, it outbox.Item) (outbox.Message, error) {
	n, err := c.Compose(ctx, tx, it)
	if err != nil {
		return outbox.Message{}, err
	}
	switch it.Channel {
	case outbox.Email:
		return RenderEmail(n)
	}
	return outbox.Message{}, fmt.Errorf("notice: no templates for channel %q", it.Channel)
}

// Compose builds the Notice for a queued item.
func (c Composer) Compose(ctx context.Context, tx *sql.Tx, it outbox.Item) (Notice, error) {
	var p Payload
	if err := json.Unmarshal(it.Payload, &p); err != nil {
		return Notice{}, fmt.Errorf("notice: payload: %w", err)
	}
	o, err := person.Lookup(ctx, tx, it.To)
	if err != nil {
		return Notice{}, err
	}
	if !o.Active {
		return Notice{}, fmt.Errorf("%w: %s is inactive", outbox.ErrSkip, o.Name) // NOT-8
	}
	if o.EmailStopped != "" && it.Channel == outbox.Email {
		return Notice{}, fmt.Errorf("%w (after a %s)", outbox.ErrStopped, o.EmailStopped) // NOT-9
	}
	switch it.Kind {
	case KindAssigned, KindReminder, KindReleased, KindClaimed:
		return c.composeAssignment(ctx, tx, it, o, p)
	case KindSummary, KindPublished, KindFrozen:
		return c.composeDay(ctx, tx, it, o, p)
	case KindOffer:
		return c.composeOffer(ctx, tx, it, o, p)
	case KindLate:
		return c.composeLate(ctx, tx, it, o, p)
	case KindStandbyInvite:
		return c.composeInvite(ctx, tx, it, o, p)
	case KindStandbyJoined:
		return c.composeJoined(ctx, tx, it, o, p)
	case KindCancelled:
		return c.composeCancelled(ctx, tx, it, o, p)
	case KindUnavailable:
		return c.composeUnavailable(ctx, tx, it, o, p)
	case KindEveningMissing:
		return c.composeEveningMissing(ctx, tx, it, o, p)
	case KindEveningDropped, KindRemoved:
		return c.composeDropped(ctx, tx, it, o, p)
	case KindEveningChanged:
		return c.composeChanged(ctx, tx, it, o, p)
	case KindAlertDigest:
		return c.composeDigest(ctx, tx, it, o, p)
	case KindLeadLineup:
		return c.composeLeadDay(ctx, tx, it, o, p)
	case KindPacket:
		return c.composePacket(ctx, tx, it, o, p)
	case KindSignIn:
		return c.composeSignIn(ctx, tx, it, o, p)
	case KindRecoveryUsed:
		return c.composeRecoveryUsed(it, o, p)
	}
	return Notice{}, fmt.Errorf("notice: unknown kind %q", it.Kind)
}

// composeAssignment builds a notice about an officer's own assignment.
func (c Composer) composeAssignment(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	if o.Ref.Kind != person.Officer {
		return Notice{}, fmt.Errorf("notice: %s notice addressed to %s, not an officer", it.Kind, o.Ref)
	}
	a, err := lineup.GetAssignment(ctx, tx, p.AssignmentID)
	if errors.Is(err, lineup.ErrNotFound) {
		return Notice{}, fmt.Errorf("%w: assignment deleted", outbox.ErrSkip)
	}
	if err != nil {
		return Notice{}, err
	}
	s, err := lineup.GetService(ctx, tx, a.ServiceID)
	if err != nil {
		return Notice{}, err
	}
	if s.Status == lineup.Cancelled {
		return Notice{}, fmt.Errorf("%w: service cancelled", outbox.ErrSkip) // NFR-7
	}
	starts, err := s.StartsAt()
	if err != nil {
		return Notice{}, err
	}
	n := Notice{Kind: it.Kind, To: o, Service: s, StartsAt: starts, Position: a.Position,
		GuideURL: c.BaseURL + "/guide/" + a.Position.Code}

	switch it.Kind {
	case KindAssigned, KindReminder:
		if a.OfficerID != o.Ref.ID || (a.State != lineup.Assigned && a.State != lineup.Confirmed) {
			return Notice{}, fmt.Errorf("%w: %s no longer holds %s", outbox.ErrSkip, o.Name, a.Position.Code)
		}
		if !c.now().Before(starts) {
			return Notice{}, fmt.Errorf("%w: service has started", outbox.ErrSkip)
		}
		if it.Kind == KindReminder {
			// NOT-2: only while unconfirmed, and only before the deadline,
			// even if it was held (NFR-9) until after.
			if a.State != lineup.Assigned {
				return Notice{}, fmt.Errorf("%w: %s has confirmed", outbox.ErrSkip, o.Name)
			}
			set, err := settings.Load(ctx, tx)
			if err != nil {
				return Notice{}, err
			}
			due, err := set.Due(s.Date)
			if err != nil {
				return Notice{}, err
			}
			if !c.now().Before(due.Deadline) {
				return Notice{}, fmt.Errorf("%w: the deadline has passed", outbox.ErrSkip)
			}
			n.Deadline = due.Deadline
		}
		confirm, err := token.New(ctx, tx, a.ID, o.Ref.ID, token.Confirm, starts)
		if err != nil {
			return Notice{}, err
		}
		release, err := token.New(ctx, tx, a.ID, o.Ref.ID, token.Release, starts)
		if err != nil {
			return Notice{}, err
		}
		n.ConfirmURL = c.BaseURL + "/a/" + confirm
		n.ReleaseURL = c.BaseURL + "/a/" + release
		if it.Kind == KindAssigned {
			n.LineupURL = fmt.Sprintf("%s/lineup/%d", c.BaseURL, s.ID)
		}
	case KindClaimed:
		// He took it, confirmed (CRC-1). He gets a release link in case he
		// can't serve after all.
		if a.OfficerID != o.Ref.ID || a.State != lineup.Confirmed {
			return Notice{}, fmt.Errorf("%w: %s no longer holds %s", outbox.ErrSkip, o.Name, a.Position.Code)
		}
		if !c.now().Before(starts) {
			return Notice{}, fmt.Errorf("%w: service has started", outbox.ErrSkip)
		}
		release, err := token.New(ctx, tx, a.ID, o.Ref.ID, token.Release, starts)
		if err != nil {
			return Notice{}, err
		}
		n.ReleaseURL = c.BaseURL + "/a/" + release
	case KindReleased:
		// Nothing to check: he released it, and this confirms that.
	}
	return n, nil
}

// trimLines removes trailing spaces and runs of blank lines left by
// template actions.
func trimLines(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}
