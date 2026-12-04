package notice_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/unavail"
)

// deadline is the default deadline for the 2027-01-03 services: 5:00 pm
// Eastern on Friday, January 1.
var deadline = time.Date(2027, 1, 1, 17, 0, 0, 0, lineup.Zone)

// NOT-2: the reminder gives the position, the deadline and fresh links.
func TestRenderReminderEmail(t *testing.T) {
	n := sample(notice.KindReminder)
	n.Deadline = deadline
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "reminder.subject", m.Subject+"\n")
	golden(t, "reminder.txt", m.Text)
	golden(t, "reminder.html", m.HTML)
	for _, want := range []string{"Lakeside 1", "Friday, January 1, 5:00 pm", "/a/CONFIRM", "/a/RELEASE"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("text or HTML missing %q", want)
		}
	}
}

func (f fx) enqueueReminder(t *testing.T, a lineup.Assignment) outbox.Item {
	t.Helper()
	if _, err := notice.EnqueueReminder(context.Background(), f.d, a, now); err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(context.Background(), f.d)
	return its[len(its)-1]
}

// NOT-2, NFR-9: a reminder goes only to a man still unconfirmed, and
// only before the deadline, even if it was held until after.
func TestComposerReminder(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	a := f.at(t, 0, "L3")
	it := f.enqueueReminder(t, a)

	m, err := f.render(t, it, deadline.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Text, "Please confirm by Friday, January 1, 5:00 pm") || len(linkRE(m.Text)) != 2 {
		t.Errorf("reminder text:\n%s", m.Text)
	}
	if _, err := f.render(t, it, deadline); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("at the deadline: err = %v, want ErrSkip", err)
	}

	tx, _ := f.d.BeginTx(ctx, nil)
	if _, err := lineup.Confirm(ctx, tx, a.ID, a.OfficerID, lineup.OfficerActor(a.OfficerID)); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
		t.Errorf("after confirming: err = %v, want ErrSkip", err)
	}
}

// NOT-1, Stage 7: the assigned email links to the service's lineup page
// (sign-in needed); the reminder doesn't.
func TestComposerAssignedLinksLineup(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	a := f.at(t, 0, "L3")
	if _, err := notice.EnqueueAssigned(ctx, f.d, a, now); err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(ctx, f.d)
	m, err := f.render(t, its[len(its)-1], now)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("/lineup/%d", a.ServiceID)
	if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
		t.Errorf("assigned email has no %s:\n%s", want, m.Text)
	}
	m, err = f.render(t, f.enqueueReminder(t, a), now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.Text, "/lineup") {
		t.Error("the reminder links to the lineup")
	}
}

func linkRE(s string) []string {
	var ls []string
	for _, f := range strings.Fields(s) {
		if strings.Contains(f, "/a/") {
			ls = append(ls, f)
		}
	}
	return ls
}

// dayItem queues a day notice and returns the item for one person.
func (f fx) dayItem(t *testing.T, kind string, to person.Ref) outbox.Item {
	t.Helper()
	ctx := context.Background()
	if _, err := notice.EnqueueDay(ctx, f.d, kind, "2027-01-03", now); err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(ctx, f.d)
	for _, it := range its {
		if it.Kind == kind && it.To == to {
			return it
		}
	}
	t.Fatalf("no %s for %s", kind, to)
	return outbox.Item{}
}

func (f fx) holders(t *testing.T, role access.Role) []person.Person {
	t.Helper()
	ps, err := access.Holders(context.Background(), f.d, role)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func (f fx) publish(t *testing.T) {
	t.Helper()
	for _, s := range f.ss {
		if _, err := f.d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, s.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func (f fx) confirm(t *testing.T, svc int, code string) {
	t.Helper()
	ctx := context.Background()
	a := f.at(t, svc, code)
	tx, _ := f.d.BeginTx(ctx, nil)
	defer tx.Rollback()
	if _, err := lineup.Confirm(ctx, tx, a.ID, a.OfficerID, lineup.OfficerActor(a.OfficerID)); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
}

// confirmAllBut confirms every assigned man except at the given codes.
func (f fx) confirmAllBut(t *testing.T, svc int, keep ...string) {
	t.Helper()
	as, _ := lineup.Assignments(context.Background(), f.d, f.ss[svc].ID)
outer:
	for _, a := range as {
		for _, k := range keep {
			if a.Position.Code == k {
				continue outer
			}
		}
		if a.State == lineup.Assigned {
			f.confirm(t, svc, a.Position.Code)
		}
	}
}

// noContacts checks a message shows no email address or phone number
// other than the recipient's own address in the header (ACC-7, NOT-6).
func noContacts(t *testing.T, m outbox.Message) {
	t.Helper()
	for _, body := range []string{m.Text, m.HTML, m.Subject} {
		if strings.Contains(body, "@") || strings.Contains(body, "+1407") || strings.Contains(body, "555") {
			t.Errorf("message %q shows contact details", m.Subject)
		}
	}
}

// NOT-3: at the deadline each administrator gets one summary for the
// day: open positions, unconfirmed men and the day-of lead.
func TestComposerDeadlineSummary(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	f.confirmAllBut(t, 0, "L3", "W8")
	f.confirmAllBut(t, 1)
	admins := f.holders(t, access.Admin)
	if len(admins) != 1 {
		t.Fatalf("admins: %+v", admins)
	}
	m, err := f.render(t, f.dayItem(t, notice.KindSummary, admins[0].Ref), deadline)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "deadline-summary.subject", m.Subject+"\n")
	golden(t, "deadline-summary.txt", m.Text)
	golden(t, "deadline-summary.html", m.HTML)
	if m.To.Address != admins[0].Email {
		t.Errorf("To = %v", m.To)
	}
	for _, want := range []string{"1st service, 9:30 am", "2nd service, 11:00 am", "Unconfirmed (2)", "Lakeside 3",
		"Open (1)", "W10", "Day-of lead: Elder Able", "Standby: BELOW TARGET, 0 of 2."} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("summary missing %q:\n%s", want, m.Text)
		}
	}
	noContacts(t, m)
	if len(linkRE(m.Text)) != 0 {
		t.Error("summary has action links")
	}
}

// STB-4: the summary names each service's standby volunteers and flags
// a service below its target.
func TestComposerSummaryStandby(t *testing.T) {
	f := newFx(t)
	f.publish(t)
	early := deadline.Add(-48 * time.Hour)
	f.joinStandby(t, 0, "Deacon Oakley", early)
	f.joinStandby(t, 0, "Deacon Norris", early.Add(time.Minute))
	f.joinStandby(t, 1, "Deacon Parker", early)
	m, err := f.render(t, f.dayItem(t, notice.KindSummary, f.holders(t, access.Admin)[0].Ref), deadline)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Standby: Deacon Oakley, Deacon Norris\n", "Standby: BELOW TARGET, 1 of 2 (Deacon Parker)."} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("summary missing %q:\n%s", want, m.Text)
		}
	}
	if !strings.Contains(m.HTML, "Standby: below target,</strong> 1 of 2 (Deacon Parker)") {
		t.Errorf("HTML summary missing the below-target line:\n%s", m.HTML)
	}
	noContacts(t, m)
}

// NOT-3, DAY-1: a service with no active day-of lead is flagged.
func TestComposerSummaryFlagsMissingLead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	var ableID int64 // the seed's default lead
	f.d.QueryRow(`SELECT officer_id FROM day_of_lead_default`).Scan(&ableID)
	if err := officer.SetActive(ctx, f.d, ableID, false); err != nil {
		t.Fatal(err)
	}
	m, err := f.render(t, f.dayItem(t, notice.KindSummary, f.holders(t, access.Admin)[0].Ref), deadline)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(m.Text, "Day-of lead: NOT SET") != 2 {
		t.Errorf("missing lead not flagged:\n%s", m.Text)
	}
}

// NOT-3, DAY-1, OFF-7: a lead unavailable for the 1st service only is
// flagged for that service.
func TestComposerSummaryFlagsLeadAway(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	f.publish(t)
	var ableID int64 // the seed's default lead
	f.d.QueryRow(`SELECT officer_id FROM day_of_lead_default`).Scan(&ableID)
	if _, err := unavail.Add(ctx, f.d, unavail.Entry{OfficerID: ableID, From: "2027-01-03", To: "2027-01-03", First: true},
		"test", "2026-12-01", now); err != nil {
		t.Fatal(err)
	}
	m, err := f.render(t, f.dayItem(t, notice.KindSummary, f.holders(t, access.Admin)[0].Ref), deadline)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(m.Text, "who is UNAVAILABLE for this service") != 1 || strings.Count(m.HTML, "unavailable for this service") != 1 {
		t.Errorf("lead away not flagged once:\n%s", m.Text)
	}
}

// NOT-11, ACC-7: viewers get the published and the final lineup, names
// only. A published notice lists only published services.
func TestComposerViewerLineups(t *testing.T) {
	f := newFx(t)
	if _, err := f.d.Exec(`UPDATE services SET status = 'published' WHERE id = ?`, f.ss[0].ID); err != nil {
		t.Fatal(err)
	}
	f.confirm(t, 0, "L1")
	viewers := f.holders(t, access.Viewer)
	if len(viewers) != 2 {
		t.Fatalf("viewers: %+v", viewers)
	}
	m, err := f.render(t, f.dayItem(t, notice.KindPublished, viewers[0].Ref), now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "lineup-published.subject", m.Subject+"\n")
	golden(t, "lineup-published.txt", m.Text)
	golden(t, "lineup-published.html", m.HTML)
	if !strings.Contains(m.Text, "1st service") || strings.Contains(m.Text, "2nd service") {
		t.Errorf("published lineup should list the 1st service only:\n%s", m.Text)
	}
	noContacts(t, m)

	f.publish(t)
	m, err = f.render(t, f.dayItem(t, notice.KindFrozen, viewers[1].Ref), deadline)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "lineup-frozen.subject", m.Subject+"\n")
	golden(t, "lineup-frozen.txt", m.Text)
	golden(t, "lineup-frozen.html", m.HTML)
	if !strings.Contains(m.Text, "2nd service") || !strings.Contains(m.Text, "now final") {
		t.Errorf("final lineup:\n%s", m.Text)
	}
	noContacts(t, m)
}

// EnqueueDay sends one message per holder per day; a repeat queues none.
func TestEnqueueDayOncePerPerson(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	for i, want := range []int{2, 0} {
		n, err := notice.EnqueueDay(ctx, f.d, notice.KindFrozen, "2027-01-03", now)
		if err != nil || n != want {
			t.Errorf("enqueue %d: %d, %v; want %d", i, n, err, want)
		}
	}
	if _, err := notice.EnqueueDay(ctx, f.d, notice.KindAssigned, "2027-01-03", now); err == nil {
		t.Error("an assignment kind was accepted as a day notice")
	}
}

// NOT-8: a day notice is skipped if its recipient no longer holds the
// role, is inactive, or every service that day is cancelled or started.
func TestComposerDaySkips(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(f fx, to person.Ref){
		"viewer role revoked": func(f fx, to person.Ref) {
			if err := access.Revoke(ctx, f.d, to, access.Viewer); err != nil {
				t.Fatal(err)
			}
		},
		"viewer deactivated": func(f fx, to person.Ref) {
			if err := access.SetActive(ctx, f.d, to, false); err != nil {
				t.Fatal(err)
			}
		},
		"services cancelled": func(f fx, _ person.Ref) {
			f.d.Exec(`UPDATE services SET status = 'cancelled'`)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFx(t)
			f.publish(t)
			to := f.holders(t, access.Viewer)[0].Ref
			it := f.dayItem(t, notice.KindFrozen, to)
			change(f, to)
			if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
				t.Errorf("err = %v, want ErrSkip", err)
			}
		})
	}
	t.Run("services started", func(t *testing.T) {
		f := newFx(t)
		f.publish(t)
		it := f.dayItem(t, notice.KindFrozen, f.holders(t, access.Viewer)[0].Ref)
		starts, _ := f.ss[1].StartsAt()
		if _, err := f.render(t, it, starts); !errors.Is(err, outbox.ErrSkip) {
			t.Errorf("err = %v, want ErrSkip", err)
		}
	})
}
