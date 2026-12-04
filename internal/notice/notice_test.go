package notice_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/roster"
	"github.com/sfdeloach/lineup/internal/staff"
	"github.com/sfdeloach/lineup/internal/token"
)

var update = flag.Bool("update", false, "rewrite golden files")

var now = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s:\n--- got ---\n%s\n--- want ---\n%s", name, path, got, want)
	}
}

func sample(kind string) notice.Notice {
	starts := time.Date(2027, 1, 3, 9, 30, 0, 0, lineup.Zone)
	return notice.Notice{
		Kind:       kind,
		To:         person.Person{Name: "Elder Able", Email: "elder.able@example.org"},
		Service:    lineup.Service{Date: "2027-01-03", StartTime: "09:30", ServiceNo: 1},
		StartsAt:   starts,
		Position:   roster.Position{Code: "L1", Side: "L", Number: 1, Bread: 1, Wine: 2},
		ConfirmURL: "http://localhost:8080/a/CONFIRMxxxxxxxxxxxxxx",
		ReleaseURL: "http://localhost:8080/a/RELEASExxxxxxxxxxxxxx",
		GuideURL:   "http://localhost:8080/guide/L1",
	}
}

// NOT-1, GEN-7: the email gives the position, trays, guide link, and
// confirm and release links.
func TestRenderAssignedEmail(t *testing.T) {
	n := sample(notice.KindAssigned)
	n.LineupURL = "http://localhost:8080/lineup/1"
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	if m.To.Address != "elder.able@example.org" || m.To.Name != "Elder Able" {
		t.Errorf("To = %v", m.To)
	}
	golden(t, "assigned.subject", m.Subject+"\n")
	golden(t, "assigned.txt", m.Text)
	golden(t, "assigned.html", m.HTML)
	for _, want := range []string{"Lakeside 1", "1 bread, 2 wine", "/a/CONFIRM", "/a/RELEASE", "/guide/L1",
		"Sunday, January 3, 2027, 9:30 am", "/lineup/1"} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("text or HTML missing %q", want)
		}
	}
}

// ACC-5: releasing sends a confirmation email.
func TestRenderReleasedEmail(t *testing.T) {
	m, err := notice.RenderEmail(sample(notice.KindReleased))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "released.subject", m.Subject+"\n")
	golden(t, "released.txt", m.Text)
	golden(t, "released.html", m.HTML)
	if strings.Contains(m.Text, "/a/") || strings.Contains(m.HTML, "/a/") {
		t.Error("release confirmation contains an action link")
	}
}

// html/template escapes names; nothing a name contains becomes markup.
func TestRenderEscapesHTML(t *testing.T) {
	n := sample(notice.KindAssigned)
	n.To.Name = `Elder <b>Able</b>`
	m, err := notice.RenderEmail(n)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.HTML, "<b>Able") {
		t.Error("name not escaped in HTML")
	}
}

// --- Composer, at send time ---

type fx struct {
	d  *sql.DB
	ss []lineup.Service
}

func newFx(t *testing.T) fx {
	t.Helper()
	d := dbtest.Seeded(t)
	date, _ := lineup.ParseDate("2027-01-03")
	ss, err := lineup.GenerateMorning(context.Background(), d, date, lineup.DefaultMorningTimes)
	if err != nil {
		t.Fatal(err)
	}
	return fx{d, ss}
}

func (f fx) at(t *testing.T, svc int, code string) lineup.Assignment {
	t.Helper()
	as, _ := lineup.Assignments(context.Background(), f.d, f.ss[svc].ID)
	for _, a := range as {
		if a.Position.Code == code {
			return a
		}
	}
	t.Fatalf("no %s", code)
	return lineup.Assignment{}
}

func (f fx) queued(t *testing.T, a lineup.Assignment) outbox.Item {
	t.Helper()
	if _, err := notice.EnqueueAssigned(context.Background(), f.d, a, now); err != nil {
		t.Fatal(err)
	}
	its, _ := outbox.List(context.Background(), f.d)
	return its[len(its)-1]
}

func (f fx) render(t *testing.T, it outbox.Item, at time.Time) (outbox.Message, error) {
	t.Helper()
	tx, err := f.d.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	c := notice.Composer{BaseURL: "http://localhost:8080", Now: func() time.Time { return at }}
	m, err := c.Render(context.Background(), tx, it)
	if err == nil {
		tx.Commit()
	}
	return m, err
}

func linkToken(t *testing.T, text, label string) string {
	t.Helper()
	i := strings.Index(text, label)
	if i < 0 {
		t.Fatalf("no %q in:\n%s", label, text)
	}
	rest := text[i:]
	j := strings.Index(rest, "/a/")
	return rest[j+3 : j+3+token.Length]
}

// ACC-5: rendering issues one confirm and one release token for exactly
// this officer and assignment, valid until the service starts.
func TestComposerIssuesScopedTokens(t *testing.T) {
	f := newFx(t)
	a := f.at(t, 1, "L2")
	m, err := f.render(t, f.queued(t, a), now)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := officer.Get(context.Background(), f.d, a.OfficerID)
	if m.To.Address != o.Email {
		t.Errorf("To = %v, want %s", m.To, o.Email)
	}
	starts, _ := f.ss[1].StartsAt()
	for label, action := range map[string]string{"Please confirm": token.Confirm, "release the position": token.Release} {
		tok, err := token.Lookup(context.Background(), f.d, linkToken(t, m.Text, label), now)
		if err != nil {
			t.Fatalf("%s link: %v", action, err)
		}
		if tok.Action != action || tok.AssignmentID != a.ID || tok.OfficerID != a.OfficerID || !tok.ExpiresAt.Equal(starts) {
			t.Errorf("%s token = %+v (service starts %s)", action, tok, starts)
		}
	}
	if !strings.Contains(m.Subject, "Sun Jan 3, 2nd service: Lakeside 2") {
		t.Errorf("subject %q", m.Subject)
	}
}

// NFR-7, NOT-8: a queued notice that no longer applies is skipped, and
// issues no tokens.
func TestComposerSkips(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(f fx, a lineup.Assignment){
		"released before sending": func(f fx, a lineup.Assignment) {
			f.d.Exec(`UPDATE assignments SET state = 'open', officer_id = NULL WHERE id = ?`, a.ID)
		},
		"service cancelled": func(f fx, a lineup.Assignment) {
			f.d.Exec(`UPDATE services SET status = 'cancelled' WHERE id = ?`, a.ServiceID)
		},
		"officer deactivated": func(f fx, a lineup.Assignment) {
			officer.SetActive(ctx, f.d, a.OfficerID, false)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFx(t)
			a := f.at(t, 0, "W7")
			it := f.queued(t, a)
			change(f, a)
			if _, err := f.render(t, it, now); !errors.Is(err, outbox.ErrSkip) {
				t.Errorf("err = %v, want ErrSkip", err)
			}
			var n int
			f.d.QueryRow(`SELECT count(*) FROM action_tokens`).Scan(&n)
			if n != 0 {
				t.Errorf("%d tokens issued for a skipped notice", n)
			}
		})
	}

	t.Run("service already started", func(t *testing.T) {
		f := newFx(t)
		it := f.queued(t, f.at(t, 0, "W7"))
		starts, _ := f.ss[0].StartsAt()
		if _, err := f.render(t, it, starts); !errors.Is(err, outbox.ErrSkip) {
			t.Errorf("err = %v, want ErrSkip", err)
		}
	})
}

// NOT-6: one outbox row per man per assignment; never a group.
func TestEnqueueAssignedOncePerAssignment(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	a := f.at(t, 0, "L1")
	for i, want := range []bool{true, false} {
		ok, err := notice.EnqueueAssigned(ctx, f.d, a, now)
		if err != nil || ok != want {
			t.Errorf("enqueue %d: %v, %v; want %v", i, ok, err, want)
		}
	}
	// The same man's 2nd-service assignment is a separate notice.
	if ok, _ := notice.EnqueueAssigned(ctx, f.d, f.at(t, 1, "L1"), now); !ok {
		t.Error("2nd-service notice not queued")
	}
}

// NOT-8, OFF-9: notices about an assignment go only to the officer who
// holds it; one addressed to a staff member is refused, or skipped if
// he's inactive. Nothing is issued either way.
func TestComposerAssignmentNoticesAreForOfficers(t *testing.T) {
	ctx := context.Background()
	for _, active := range []bool{true, false} {
		f := newFx(t)
		a := f.at(t, 0, "W7")
		s, err := staff.Create(ctx, f.d, staff.Staff{Name: "Assistant Quinn", Active: active, Email: "assistant.quinn@example.org"})
		if err != nil {
			t.Fatal(err)
		}
		p, _ := json.Marshal(notice.Payload{AssignmentID: a.ID})
		if _, err := outbox.Enqueue(ctx, f.d, outbox.Item{SendKey: "odd", Kind: notice.KindAssigned,
			To: person.StaffRef(s.ID), Payload: p}, now); err != nil {
			t.Fatal(err)
		}
		its, _ := outbox.List(ctx, f.d)
		_, err = f.render(t, its[len(its)-1], now)
		if active && (err == nil || errors.Is(err, outbox.ErrSkip)) {
			t.Errorf("active staff: err = %v, want a render error", err)
		}
		if !active && !errors.Is(err, outbox.ErrSkip) {
			t.Errorf("inactive staff: err = %v, want ErrSkip", err)
		}
		var n int
		f.d.QueryRow(`SELECT count(*) FROM action_tokens`).Scan(&n)
		if n != 0 {
			t.Errorf("%d tokens issued", n)
		}
	}
}
