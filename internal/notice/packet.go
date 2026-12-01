package notice

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/packet"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/rotation"
)

// KindPacket is the fallback packet (NFR-13), sent to the restricted
// mailbox holding the packet role, with its files attached.
const KindPacket = "fallback-packet"

// Why a packet is sent.
const (
	PacketWeekly  = "week"
	PacketPublish = "publish"
	PacketFreeze  = "freeze"
)

// EnqueuePacket queues the fallback packet to each holder of the packet
// role, one message each (NOT-6). key makes it once per occasion, such
// as the date published. It returns how many hold the role, so the
// caller can alert when nobody does.
func EnqueuePacket(ctx context.Context, q outbox.Querier, reason, key string, now time.Time) (int, error) {
	ps, err := access.Holders(ctx, q, access.Packet)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(Payload{Reason: reason})
	for _, p := range ps {
		if _, err := outbox.Enqueue(ctx, q, outbox.Item{
			SendKey: fmt.Sprintf("%s:%s:%s:%s", KindPacket, reason, key, p.Ref), Channel: ChannelFor(p),
			Kind: KindPacket, To: p.Ref, Payload: payload,
		}, now); err != nil {
			return len(ps), err
		}
	}
	return len(ps), nil
}

// BuildPacket gathers the fallback packet as it stands now: the active
// officers with contacts, both base rosters, the next upcoming lineups
// that haven't started, and the rotation order.
func BuildPacket(ctx context.Context, q outbox.Querier, now time.Time) (packet.Packet, error) {
	p := packet.Packet{AsOf: now.In(lineup.Zone)}
	os, err := officer.List(ctx, q)
	if err != nil {
		return p, err
	}
	for _, o := range os {
		if o.Active {
			p.Officers = append(p.Officers, o)
		}
	}
	for _, team := range []string{"A", "B"} {
		for _, no := range []int{1, 2} {
			es, err := roster.List(ctx, q, team, no)
			if err != nil {
				return p, err
			}
			p.Rosters = append(p.Rosters, packet.Roster{Team: team, ServiceNo: no, Entries: es})
		}
	}
	ss, err := lineup.UpcomingServices(ctx, q, now.In(lineup.Zone).Format(lineup.DateLayout))
	if err != nil {
		return p, err
	}
	for _, s := range ss {
		if len(p.Lineups) == packet.Lineups {
			break
		}
		if s.Status == lineup.Cancelled {
			continue
		}
		l, err := DayLineup(ctx, q, s)
		if err != nil {
			return p, err
		}
		if !now.Before(l.StartsAt) {
			continue
		}
		pl := packet.Lineup{Name: l.StartsAt.Format("Monday, January 2, 2006") + ", " + l.Name(), Date: s.Date,
			Lead: l.Lead, Evening: l.Evening, Preacher: l.Preacher, Standby: l.Standby}
		switch {
		case s.Status == lineup.Draft:
			pl.State = "Draft: not yet published"
		case s.Frozen():
			pl.State = "Final"
		default:
			pl.State = "Published"
		}
		for _, r := range l.Rows {
			pl.Rows = append(pl.Rows, packet.Row{Code: r.Code, Position: r.Position, Name: r.Name, Status: r.Status, Trays: r.Trays})
		}
		p.Lineups = append(p.Lineups, pl)
	}
	if p.Rotation, err = rotation.Order(ctx, q); err != nil {
		return p, err
	}
	return p, nil
}

// composePacket builds the packet message for a mailbox that still
// holds the packet role, with the files attached.
func (c Composer) composePacket(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	ok, err := access.Has(ctx, tx, o.Ref, access.Packet)
	if err != nil {
		return Notice{}, err
	}
	if !ok {
		return Notice{}, fmt.Errorf("%w: %s no longer receives the packet", outbox.ErrSkip, o.Name)
	}
	pk, err := BuildPacket(ctx, tx, c.now())
	if err != nil {
		return Notice{}, err
	}
	fs, err := packet.Files(pk)
	if err != nil {
		return Notice{}, err
	}
	n := Notice{Kind: it.Kind, To: o, Date: pk.AsOf, Reason: p.Reason, Packet: &pk}
	for _, f := range fs {
		n.Attachments = append(n.Attachments, outbox.Attachment{Name: f.Name, Type: f.Type, Data: f.Data})
	}
	return n, nil
}

// PacketWhy says why a packet was sent.
func (n Notice) PacketWhy() string {
	switch n.Reason {
	case PacketPublish:
		return "a date's lineups were published"
	case PacketFreeze:
		return "a date's lineups became final at the deadline"
	}
	return "it is sent every week"
}
