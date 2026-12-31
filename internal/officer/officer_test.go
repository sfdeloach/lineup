package officer_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/officer"
)

func TestValidate(t *testing.T) {
	ok := officer.Officer{Name: "Elder Able", Office: officer.RE, Email: "elder.able@example.org"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid RE: %v", err)
	}
	cases := map[string]officer.Officer{
		"blank name":      {Name: " ", Office: officer.RE, Email: "a@example.org"},
		"unknown office":  {Name: "X", Office: "BISHOP", Email: "a@example.org"},
		"RE with team":    {Name: "X", Office: officer.RE, Team: "A", Email: "a@example.org"},
		"TE with team":    {Name: "X", Office: officer.TE, Team: "B", Email: "a@example.org"},
		"deacon no team":  {Name: "X", Office: officer.Deacon, Email: "a@example.org"},
		"deacon bad team": {Name: "X", Office: officer.Deacon, Team: "C", Email: "a@example.org"},
		"bad email":       {Name: "X", Office: officer.RE, Email: "not-an-email"},
		"email with name": {Name: "X", Office: officer.RE, Email: "X <a@example.org>"},
	}
	for name, o := range cases {
		if err := o.Validate(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// OFF-1: officer record holds name, office, team (deacons only), active, email.
func TestCreateGet(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{
		Name: "Deacon Baker", Office: officer.Deacon, Team: "A", Active: true, Email: "deacon.baker@example.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := officer.Get(ctx, d, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != o {
		t.Errorf("got %+v, want %+v", got, o)
	}
	if _, err := officer.Get(ctx, d, 999); !errors.Is(err, officer.ErrNotFound) {
		t.Errorf("missing officer: err = %v, want ErrNotFound", err)
	}

	// Emails are unique, ignoring case.
	_, err = officer.Create(ctx, d, officer.Officer{
		Name: "Deacon Other", Office: officer.Deacon, Team: "B", Active: true, Email: "Deacon.Baker@example.org",
	})
	if err == nil {
		t.Error("duplicate email: want error")
	}
}

// OFF-1: mobile numbers are checked on entry and stored as E.164.
func TestNormalizeMobile(t *testing.T) {
	ok := map[string]string{
		"":                 "",
		"(407) 555-0100":   "+14075550100",
		"407.555.0101":     "+14075550101",
		"407 555 0102":     "+14075550102",
		"+1 407 555 0103":  "+14075550103",
		"1-407-555-0104":   "+14075550104",
		"  +14075550105  ": "+14075550105",
	}
	for in, want := range ok {
		got, err := officer.NormalizeMobile(in)
		if err != nil || got != want {
			t.Errorf("NormalizeMobile(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"555-0100",         // too short
		"123-555-0100",     // area code starts with 1
		"407-155-0100",     // exchange starts with 1
		"+44 20 7946 0000", // not North American (not supported yet)
		"407-555-010x",     // letters
		"407 555 0100 ext", // trailing text
		"+",
	}
	for _, in := range bad {
		if got, err := officer.NormalizeMobile(in); !errors.Is(err, officer.ErrBadMobile) {
			t.Errorf("NormalizeMobile(%q) = %q, %v; want ErrBadMobile", in, got, err)
		}
	}
}

// OFF-1: the mobile is normalized when created and can be changed later;
// the database refuses anything that isn't E.164.
func TestMobileStored(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{
		Name: "Elder Able", Office: officer.RE, Active: true,
		Email: "elder.able@example.org", Mobile: "(407) 555-0100",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := officer.Get(ctx, d, o.ID); got.Mobile != "+14075550100" {
		t.Errorf("mobile = %q, want +14075550100", got.Mobile)
	}
	if err := officer.SetMobile(ctx, d, o.ID, "407 555 0199"); err != nil {
		t.Fatal(err)
	}
	if got, _ := officer.Get(ctx, d, o.ID); got.Mobile != "+14075550199" {
		t.Errorf("after SetMobile: mobile = %q", got.Mobile)
	}
	if err := officer.SetMobile(ctx, d, o.ID, "nope"); !errors.Is(err, officer.ErrBadMobile) {
		t.Errorf("bad mobile: err = %v", err)
	}
	if err := officer.SetMobile(ctx, d, o.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := officer.Get(ctx, d, o.ID); got.Mobile != "" {
		t.Errorf("cleared mobile = %q", got.Mobile)
	}
	for _, m := range []string{"4075550100", "+04075550100", "+1407555010a", "+1234567"} {
		if _, err := d.ExecContext(ctx, `UPDATE officers SET mobile = ? WHERE id = ?`, m, o.ID); err == nil {
			t.Errorf("database accepted mobile %q", m)
		}
	}
}

// OFF-1: Update stores the edited fields, normalizes the mobile, and
// reports problems by field, including an email already in use.
func TestUpdate(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	a, err := officer.Create(ctx, d, officer.Officer{Name: "Deacon Baker", Office: officer.Deacon, Team: "A",
		Active: true, Email: "deacon.baker@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := officer.Create(ctx, d, officer.Officer{Name: "Elder Able", Office: officer.RE, Active: true,
		Email: "elder.able@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	a.Name, a.Team, a.Mobile = "  Deacon Barker ", "B", "(407) 555-0123"
	got, err := officer.Update(ctx, d, a)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Deacon Barker" || got.Team != "B" || got.Mobile != "+14075550123" || !got.Active {
		t.Errorf("after Update: %+v", got)
	}

	fields := func(err error) check.Problems {
		var ce *check.Error
		if !errors.As(err, &ce) {
			t.Fatalf("err = %v, want *check.Error", err)
		}
		return ce.Problems
	}
	b.Email = "DEACON.BAKER@example.org"
	if p := fields(func() error { _, err := officer.Update(ctx, d, b); return err }()); p["email"] == "" {
		t.Errorf("email in use: problems %v", p)
	}
	bad := officer.Officer{ID: b.ID, Name: "", Office: officer.Deacon, Email: "nope", Mobile: "555"}
	p := fields(func() error { _, err := officer.Update(ctx, d, bad); return err }())
	if p["mobile"] == "" {
		t.Errorf("bad mobile: problems %v", p)
	}
	bad.Mobile = ""
	p = fields(func() error { _, err := officer.Update(ctx, d, bad); return err }())
	for _, f := range []string{"name", "team", "email"} {
		if p[f] == "" {
			t.Errorf("no problem reported for %s: %v", f, p)
		}
	}
	if _, err := officer.Update(ctx, d, officer.Officer{ID: 999, Name: "X", Office: officer.RE, Email: "x@example.org"}); !errors.Is(err, officer.ErrNotFound) {
		t.Errorf("missing officer: err = %v", err)
	}
}

// REC-3: deactivating stamps when he left, which starts the clock for
// deleting his contact details; reactivating clears it. Once his email
// is deleted he can't be reactivated until a new one is entered, and an
// active officer can never be left without an email.
func TestDeactivatedStamp(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{
		Name: "Elder Able", Office: officer.RE, Active: true, Email: "elder.able@example.org", Mobile: "+14075550101",
	})
	if err != nil {
		t.Fatal(err)
	}
	stamp := func() (deactivated, deleted *string) {
		t.Helper()
		if err := d.QueryRow(`SELECT deactivated_at, contact_deleted_at FROM officers WHERE id = ?`, o.ID).
			Scan(&deactivated, &deleted); err != nil {
			t.Fatal(err)
		}
		return
	}
	if at, _ := stamp(); at != nil {
		t.Fatalf("active officer: deactivated_at = %q, want NULL", *at)
	}
	if err := officer.SetActive(ctx, d, o.ID, false); err != nil {
		t.Fatal(err)
	}
	if at, _ := stamp(); at == nil {
		t.Fatal("deactivated officer: deactivated_at is NULL")
	}

	// His contact details deleted (as records.ForgetContacts does).
	if _, err := d.Exec(`UPDATE officers SET email = NULL, mobile = NULL,
		contact_deleted_at = '2027-01-01T00:00:00Z' WHERE id = ?`, o.ID); err != nil {
		t.Fatal(err)
	}
	got, err := officer.Get(ctx, d, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != "" || got.Mobile != "" || got.ContactDeleted != "2027-01-01T00:00:00Z" || got.Name != "Elder Able" {
		t.Errorf("after deletion: %+v", got)
	}
	if err := officer.SetActive(ctx, d, o.ID, true); !errors.Is(err, officer.ErrNoEmail) {
		t.Fatalf("reactivate without email: err = %v, want ErrNoEmail", err)
	}
	if _, err := d.Exec(`UPDATE officers SET active = 1 WHERE id = ?`, o.ID); err == nil {
		t.Fatal("database let an officer with no email be active")
	}

	got.Email = "elder.able.new@example.org"
	if _, err := officer.Update(ctx, d, got); err != nil {
		t.Fatal(err)
	}
	if err := officer.SetActive(ctx, d, o.ID, true); err != nil {
		t.Fatal(err)
	}
	if at, del := stamp(); at != nil || del != nil {
		t.Errorf("reactivated: deactivated_at = %v, contact_deleted_at = %v, want both NULL", at, del)
	}
	if err := officer.SetActive(ctx, d, 999, true); !errors.Is(err, officer.ErrNotFound) {
		t.Errorf("missing officer: err = %v, want ErrNotFound", err)
	}
}

// NOT-9: a bounce or complaint stops email; changing the address (not
// just its case) or resuming clears it.
func TestEmailStopped(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	o, err := officer.Create(ctx, d, officer.Officer{
		Name: "Elder Able", Office: officer.RE, Active: true, Email: "elder.able@example.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	stop := func(kind string) {
		t.Helper()
		if _, err := d.Exec(`UPDATE officers SET email_stopped = ?, email_stopped_at = '2027-01-01T00:00:00Z' WHERE id = ?`, kind, o.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE officers SET email_stopped = 'spam' WHERE id = ?`, o.ID); err == nil {
		t.Error("database took an unknown reason")
	}
	if ok, err := officer.ResumeEmail(ctx, d, o.ID); ok || err != nil {
		t.Errorf("resume when not stopped = %v, %v", ok, err)
	}

	stop("bounce")
	got, _ := officer.Get(ctx, d, o.ID)
	if got.EmailStopped != "bounce" || got.EmailStoppedAt != "2027-01-01T00:00:00Z" {
		t.Fatalf("stopped: %+v", got)
	}
	got.Email = "Elder.Able@example.org" // case only: the same mailbox
	if _, err := officer.Update(ctx, d, got); err != nil {
		t.Fatal(err)
	}
	if got, _ = officer.Get(ctx, d, o.ID); got.EmailStopped != "bounce" {
		t.Error("a change of case cleared the stop")
	}
	got.Mobile = "+14075550101" // other fields: still stopped
	if got, err = officer.Update(ctx, d, got); err != nil || got.EmailStopped != "bounce" {
		t.Errorf("after a mobile change: %+v, %v", got, err)
	}
	got.Email = "elder.able.new@example.org"
	if got, err = officer.Update(ctx, d, got); err != nil || got.EmailStopped != "" || got.EmailStoppedAt != "" {
		t.Errorf("after a new address: %+v, %v", got, err)
	}

	stop("complaint")
	if ok, err := officer.ResumeEmail(ctx, d, o.ID); !ok || err != nil {
		t.Errorf("resume = %v, %v", ok, err)
	}
	if got, _ = officer.Get(ctx, d, o.ID); got.EmailStopped != "" {
		t.Errorf("after resume: %+v", got)
	}
}

// The form refuses what the database would (email LIKE '_%@_%._%').
func TestValidEmail(t *testing.T) {
	for in, want := range map[string]bool{
		"elder.able@example.org": true, "a@mail.example.test": true, "+a@example.org": true,
		"elder.able@example": false, "a@.org": false, "a@example.": false, "example.org": false,
		"Elder Able <elder.able@example.org>": false, "": false,
	} {
		if got := officer.ValidEmail(in); got != want {
			t.Errorf("ValidEmail(%q) = %v", in, got)
		}
	}
}
