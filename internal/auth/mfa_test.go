package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
)

// testBox is a Box with a fixed key, different for each n.
func testBox(n byte) *totp.Box { return totp.NewBox(keyfile.Key{n}) }

func inTx(t *testing.T, d *sql.DB, fn func(*sql.Tx)) {
	t.Helper()
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	fn(tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// ACC-6: setting up the app, its codes, recovery codes, and a reset.
func TestEnrolAndCodes(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	avery := person.StaffRef(staffID(t, d, "Admin Avery"))
	box := testBox(1)

	if ok, _ := auth.Enrolled(ctx, d, avery); ok {
		t.Fatal("enrolled before starting")
	}
	first, err := auth.StartEnrol(ctx, d, box, avery, now)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.StartEnrol(ctx, d, box, avery, now) // starting again replaces it
	if err != nil || string(secret) == string(first) {
		t.Fatalf("restart: %v", err)
	}
	if got, ok, _ := auth.Pending(ctx, d, box, avery); !ok || string(got) != string(secret) {
		t.Error("pending secret not the latest")
	}
	// A code from the first secret, or a wrong code, doesn't confirm it.
	inTx(t, d, func(tx *sql.Tx) {
		for _, bad := range []string{totp.Code(first, now), "000000"} {
			if _, ok, err := auth.ConfirmEnrol(ctx, tx, box, avery, bad, now); ok || err != nil {
				t.Errorf("%q confirmed: %v", bad, err)
			}
		}
	})
	var codes []string
	inTx(t, d, func(tx *sql.Tx) {
		var ok bool
		codes, ok, err = auth.ConfirmEnrol(ctx, tx, box, avery, totp.Code(secret, now), now)
		if !ok || err != nil || len(codes) != totp.RecoveryCount {
			t.Fatalf("confirm: %v %v %d", ok, err, len(codes))
		}
	})
	if ok, _ := auth.Enrolled(ctx, d, avery); !ok {
		t.Fatal("not enrolled")
	}
	if _, err := auth.StartEnrol(ctx, d, box, avery, now); !errors.Is(err, auth.ErrEnrolled) {
		t.Errorf("enrolling twice: %v", err)
	}

	// The code used to confirm doesn't work again; the next one does, once.
	if ok, _ := auth.CheckCode(ctx, d, box, avery, totp.Code(secret, now), now); ok {
		t.Error("the confirming code worked again")
	}
	later := now.Add(totp.Period)
	if ok, _ := auth.CheckCode(ctx, d, box, avery, totp.Code(secret, later), later); !ok {
		t.Error("the next code refused")
	}
	if ok, _ := auth.CheckCode(ctx, d, box, avery, totp.Code(secret, later), later); ok {
		t.Error("a code worked twice")
	}

	// Recovery codes: each once, typed any way.
	inTx(t, d, func(tx *sql.Tx) {
		left, ok, err := auth.UseRecovery(ctx, tx, avery, "  "+codes[0][:5]+codes[0][6:]+" ", now)
		if !ok || err != nil || left != totp.RecoveryCount-1 {
			t.Errorf("use: %d %v %v", left, ok, err)
		}
		if _, ok, _ := auth.UseRecovery(ctx, tx, avery, codes[0], now); ok {
			t.Error("a recovery code worked twice")
		}
		if _, ok, _ := auth.UseRecovery(ctx, tx, avery, "not-a-code", now); ok {
			t.Error("junk accepted")
		}
	})
	// A new set replaces the old.
	inTx(t, d, func(tx *sql.Tx) {
		fresh, err := auth.NewRecoveryCodes(ctx, tx, avery, now)
		if err != nil || len(fresh) != totp.RecoveryCount {
			t.Fatal(err)
		}
		if _, ok, _ := auth.UseRecovery(ctx, tx, avery, codes[1], now); ok {
			t.Error("an old code worked after a new set")
		}
	})

	// A reset removes the app and the codes and signs him out.
	raw, _, _ := auth.Start(ctx, d, avery, now)
	inTx(t, d, func(tx *sql.Tx) {
		if ok, err := auth.Reset(ctx, tx, "cli", avery, now); !ok || err != nil {
			t.Fatalf("reset: %v %v", ok, err)
		}
	})
	if ok, _ := auth.Enrolled(ctx, d, avery); ok {
		t.Error("still enrolled after reset")
	}
	if n, _ := auth.RecoveryLeft(ctx, d, avery); n != 0 {
		t.Errorf("%d codes after reset", n)
	}
	if _, err := auth.Lookup(ctx, d, raw, now); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("still signed in after reset: %v", err)
	}

	// The audit log has each step, under him, without secrets.
	es, _ := audit.List(ctx, d, 10)
	var acts []string
	for _, e := range es {
		if e.Subject == "Admin Avery" {
			acts = append(acts, e.Actor+" "+e.Action)
		}
		if e.Detail != "" {
			t.Errorf("audit detail %q", e.Detail)
		}
	}
	want := []string{"cli totp-reset", avery.String() + " recovery-codes-new", avery.String() + " recovery-code-used", avery.String() + " totp-enrolled"}
	if len(acts) != len(want) {
		t.Fatalf("audit %v", acts)
	}
	for i := range want {
		if acts[i] != want[i] {
			t.Errorf("audit[%d] = %q, want %q", i, acts[i], want[i])
		}
	}
}

// Five wrong codes end the session.
func TestFailures(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	avery := person.StaffRef(staffID(t, d, "Admin Avery"))
	raw, s, _ := auth.Start(ctx, d, avery, now)
	for i := 1; i <= auth.MaxFailures; i++ {
		ended, err := auth.Failed(ctx, d, s.ID)
		if err != nil || ended != (i == auth.MaxFailures) {
			t.Fatalf("failure %d: ended=%v %v", i, ended, err)
		}
	}
	if _, err := auth.Lookup(ctx, d, raw, now.Add(time.Second)); !errors.Is(err, auth.ErrInvalid) {
		t.Errorf("session after 5 failures: %v", err)
	}
}
