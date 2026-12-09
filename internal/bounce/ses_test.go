package bounce

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/staff"
)

func sample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParse(t *testing.T) {
	for _, c := range []struct {
		file, kind, sub, id string
		recipients          int
	}{
		{"bounce-permanent", Bounce, "General", "0100018c-test-0001-000000", 1},
		{"bounce-transient", SoftBounce, "MailboxFull", "0100018c-test-0002-000000", 1},
		{"bounce-suppressed", Bounce, "Suppressed", "0100018c-test-0003-000000", 1}, // event publishing form
		{"complaint", Complaint, "abuse", "0100018c-test-0004-000000", 1},
	} {
		r, err := Parse(sample(t, c.file))
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if r.Kind != c.kind || r.SubType != c.sub || r.MessageID != c.id || len(r.recipients) != c.recipients {
			t.Errorf("%s: %+v", c.file, r)
		}
	}
	if _, err := Parse(sample(t, "delivery")); !errors.Is(err, ErrIgnored) {
		t.Errorf("delivery: %v, want ErrIgnored", err)
	}
	for _, bad := range []string{
		"not json",
		`{"notificationType":"Bounce","mail":{"messageId":"x"}}`,
		`{"notificationType":"Bounce","bounce":{"bounceType":"Permanent"},"mail":{}}`,
	} {
		if _, err := Parse(bad); err == nil || errors.Is(err, ErrIgnored) {
			t.Errorf("%q: %v, want an error", bad, err)
		}
	}
	// A subtype that isn't a short word is never passed on to the log.
	r, err := Parse(`{"notificationType":"Complaint","complaint":{"complaintFeedbackType":"x elder.able@example.org"},"mail":{"messageId":"m"}}`)
	if err != nil || r.SubType != "other" {
		t.Errorf("odd subtype: %+v, %v", r, err)
	}
}

var now = time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)

// sent queues a message to to, marked sent with this provider ID.
func sent(t *testing.T, d *sql.DB, to person.Ref, id string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := outbox.Enqueue(ctx, d, outbox.Item{SendKey: "test:" + id, Kind: "assigned", To: to}, now); err != nil {
		t.Fatal(err)
	}
	var oid int64
	if err := d.QueryRow(`UPDATE outbox SET status = 'sent', provider_message_id = ? WHERE send_key = ? RETURNING id`,
		id, "test:"+id).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func report(t *testing.T, d *sql.DB, oid int64) string {
	t.Helper()
	var r sql.NullString
	if err := d.QueryRow(`SELECT report FROM outbox WHERE id = ?`, oid).Scan(&r); err != nil {
		t.Fatal(err)
	}
	return r.String
}

// NOT-9: a report marks its message; a permanent bounce or a complaint
// stops email to the person, in the audit log, never with an address.
func TestApply(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	able, err := officer.ByName(ctx, d, "Elder Able")
	if err != nil {
		t.Fatal(err)
	}
	ford, err := staff.ByName(ctx, d, "Assistant Ford")
	if err != nil {
		t.Fatal(err)
	}
	ableRef, fordRef := person.OfficerRef(able.ID), person.StaffRef(ford.ID)

	// A soft bounce marks the message only.
	soft := sent(t, d, ableRef, "0100018c-test-0002-000000")
	r, _ := Parse(sample(t, "bounce-transient"))
	res, err := Apply(ctx, d, r, now)
	if err != nil || !res.Matched || !res.Applied || res.Stopped || res.OutboxID != soft || res.To != ableRef {
		t.Fatalf("soft bounce: %+v, %v", res, err)
	}
	if report(t, d, soft) != SoftBounce {
		t.Error("soft bounce not recorded")
	}
	if o, _ := officer.Get(ctx, d, able.ID); o.EmailStopped != "" {
		t.Error("a soft bounce stopped email")
	}

	// A permanent bounce stops email; a repeat changes nothing.
	hard := sent(t, d, ableRef, "0100018c-test-0001-000000")
	r, _ = Parse(sample(t, "bounce-permanent"))
	if res, err = Apply(ctx, d, r, now); err != nil || !res.Applied || !res.Stopped {
		t.Fatalf("permanent bounce: %+v, %v", res, err)
	}
	if o, _ := officer.Get(ctx, d, able.ID); o.EmailStopped != Bounce || o.EmailStoppedAt != "2027-01-01T16:00:00Z" {
		t.Errorf("after a permanent bounce: %+v", o)
	}
	if res, err = Apply(ctx, d, r, now.Add(time.Minute)); err != nil || !res.Matched || res.Applied || res.Stopped {
		t.Errorf("repeat: %+v, %v", res, err)
	}
	var n int
	d.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'stop email' AND actor = 'system'
		AND subject_kind = 'officer' AND subject_id = ? AND detail = 'after a bounce (NOT-9)'`, able.ID).Scan(&n)
	if n != 1 {
		t.Errorf("%d audit entries, want 1", n)
	}

	// A complaint on another message: marked, but he is already stopped
	// (for the bounce), so no second stop.
	comp := sent(t, d, ableRef, "0100018c-test-0004-000000")
	r, _ = Parse(sample(t, "complaint"))
	if res, err = Apply(ctx, d, r, now); err != nil || !res.Applied || res.Stopped {
		t.Errorf("complaint while stopped: %+v, %v", res, err)
	}
	if report(t, d, comp) != Complaint || report(t, d, hard) != Bounce {
		t.Error("reports not kept per message")
	}

	// A staff member, named as "Name <address>".
	sent(t, d, fordRef, "0100018c-test-0003-000000")
	r, _ = Parse(sample(t, "bounce-suppressed"))
	if res, err = Apply(ctx, d, r, now); err != nil || !res.Stopped || res.To != fordRef {
		t.Errorf("staff: %+v, %v", res, err)
	}
	if s, _ := staff.Get(ctx, d, ford.ID); s.EmailStopped != Bounce {
		t.Errorf("staff after: %+v", s)
	}

	// Unmatched, and a message not marked sent: nothing happens.
	r.MessageID = "0100018c-nobody-000000"
	if res, err = Apply(ctx, d, r, now); err != nil || res.Matched {
		t.Errorf("unmatched: %+v, %v", res, err)
	}

	if n := count(t, d, `SELECT count(*) FROM audit_log WHERE detail LIKE '%@%' OR subject_name LIKE '%@%'`); n != 0 {
		t.Error("audit log holds an address")
	}
}

// A late report about an address he no longer has doesn't stop his new
// one; the message is still marked, so the administrator hears of it.
func TestApplyOldAddress(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	able, _ := officer.ByName(ctx, d, "Elder Able")
	oid := sent(t, d, person.OfficerRef(able.ID), "0100018c-test-0001-000000")
	able.Email = "elder.able.new@example.org"
	if _, err := officer.Update(ctx, d, able); err != nil {
		t.Fatal(err)
	}
	r, _ := Parse(sample(t, "bounce-permanent"))
	res, err := Apply(ctx, d, r, now)
	if err != nil || !res.Applied || res.Stopped {
		t.Errorf("%+v, %v", res, err)
	}
	if o, _ := officer.Get(ctx, d, able.ID); o.EmailStopped != "" {
		t.Error("new address stopped")
	}
	if report(t, d, oid) != Bounce {
		t.Error("report not recorded")
	}
}

func count(t *testing.T, d *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The samples hold only invented addresses (NFR-14).
func TestSamplesInvented(t *testing.T) {
	for _, f := range []string{"bounce-permanent", "bounce-transient", "bounce-suppressed", "complaint", "delivery"} {
		s := sample(t, f)
		for _, part := range strings.Split(s, "@")[1:] {
			if !strings.HasPrefix(part, "example.") {
				t.Errorf("%s: address at %q", f, part[:min(20, len(part))])
			}
		}
	}
}
