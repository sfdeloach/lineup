package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/totp"
)

// enrol sets up p's app with box and returns the secret.
func enrol(t *testing.T, d *sql.DB, box *totp.Box, p person.Ref, now time.Time) []byte {
	t.Helper()
	ctx := context.Background()
	secret, err := auth.StartEnrol(ctx, d, box, p, now)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, d, func(tx *sql.Tx) {
		if _, ok, err := auth.ConfirmEnrol(ctx, tx, box, p, totp.Code(secret, now), now); !ok || err != nil {
			t.Fatalf("confirm %s: %v %v", p, ok, err)
		}
	})
	return secret
}

func sealedOf(t *testing.T, d *sql.DB, p person.Ref) []byte {
	t.Helper()
	col := "staff_id"
	if p.Kind == person.Officer {
		col = "officer_id"
	}
	var b []byte
	if err := d.QueryRow(`SELECT sealed FROM totp WHERE `+col+` = ?`, p.ID).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

// ACC-6, NFR-4: the database holds only the sealed secret, and a wrong
// or missing key never lets anyone through.
func TestSecretSealedAtRest(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	avery := person.StaffRef(staffID(t, d, "Admin Avery"))
	box := testBox(1)
	secret := enrol(t, d, box, avery, now)

	sealed := sealedOf(t, d, avery)
	if len(sealed) != totp.SealedSize || bytes.Contains(sealed, secret[:8]) ||
		bytes.Contains(sealed, []byte(totp.Encode(secret)[:8])) {
		t.Fatalf("stored %d bytes, holding the secret in the clear", len(sealed))
	}

	later := now.Add(totp.Period)
	code := totp.Code(secret, later)
	if ok, err := auth.CheckCode(ctx, d, testBox(2), avery, code, later); ok || !errors.Is(err, totp.ErrOtherKey) {
		t.Errorf("wrong key: ok %v, err %v; want ErrOtherKey", ok, err)
	}
	if ok, err := auth.CheckCode(ctx, d, nil, avery, code, later); ok || !errors.Is(err, auth.ErrNoKey) {
		t.Errorf("no key: ok %v, err %v; want ErrNoKey", ok, err)
	}
	if _, err := auth.StartEnrol(ctx, d, nil, avery, now); !errors.Is(err, auth.ErrNoKey) {
		t.Errorf("enrol with no key: %v", err)
	}
	// The wrong key used nothing up: the right one still takes the code.
	if ok, err := auth.CheckCode(ctx, d, box, avery, code, later); !ok || err != nil {
		t.Errorf("right key after wrong: ok %v, err %v", ok, err)
	}

	// A sealed secret moved to another person's row doesn't open.
	var other int64
	d.QueryRow(`SELECT id FROM officers ORDER BY id LIMIT 1`).Scan(&other)
	baker := person.OfficerRef(other)
	if _, err := d.Exec(`INSERT INTO totp (officer_id, sealed, created_at, confirmed_at) VALUES (?, ?, 'x', 'x')`,
		other, sealed); err != nil {
		t.Fatal(err)
	}
	if ok, err := auth.CheckCode(ctx, d, box, baker, totp.Code(secret, later.Add(totp.Period)), later.Add(totp.Period)); ok || !errors.Is(err, totp.ErrSealed) {
		t.Errorf("copied row: ok %v, err %v; want ErrSealed", ok, err)
	}
	// A pending secret under another key is an error too.
	if _, err := d.Exec(`DELETE FROM totp WHERE officer_id = ?`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.StartEnrol(ctx, d, testBox(2), baker, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := auth.Pending(ctx, d, box, baker); ok || !errors.Is(err, totp.ErrOtherKey) {
		t.Errorf("pending, wrong key: ok %v, err %v", ok, err)
	}
}

// ACC-6: rotating the TOTP key reseals every app, or none.
func TestRekey(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Seeded(t)
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	avery := person.StaffRef(staffID(t, d, "Admin Avery"))
	var oid int64
	d.QueryRow(`SELECT id FROM officers ORDER BY id LIMIT 1`).Scan(&oid)
	officer := person.OfficerRef(oid)
	oldBox, newBox := testBox(1), testBox(2)
	sa := enrol(t, d, oldBox, avery, now)
	so := enrol(t, d, oldBox, officer, now)

	if n, err := auth.SealedWithOther(ctx, d, oldBox); n != 0 || err != nil {
		t.Errorf("SealedWithOther(old) = %d, %v", n, err)
	}
	if n, _ := auth.SealedWithOther(ctx, d, newBox); n != 2 {
		t.Errorf("SealedWithOther(new) before rekey = %d, want 2", n)
	}

	// Rekeying from the wrong key refuses and changes nothing.
	before := sealedOf(t, d, avery)
	tx, _ := d.Begin()
	if _, err := auth.Rekey(ctx, tx, testBox(3), newBox); !errors.Is(err, totp.ErrOtherKey) {
		t.Errorf("rekey from the wrong key: %v", err)
	}
	tx.Rollback()
	if !bytes.Equal(sealedOf(t, d, avery), before) {
		t.Error("a refused rekey changed a row")
	}

	inTx(t, d, func(tx *sql.Tx) {
		if n, err := auth.Rekey(ctx, tx, oldBox, newBox); n != 2 || err != nil {
			t.Fatalf("Rekey = %d, %v", n, err)
		}
	})
	if n, _ := auth.SealedWithOther(ctx, d, newBox); n != 0 {
		t.Errorf("SealedWithOther(new) after rekey = %d", n)
	}
	later := now.Add(totp.Period)
	for p, s := range map[person.Ref][]byte{avery: sa, officer: so} {
		if ok, err := auth.CheckCode(ctx, d, newBox, p, totp.Code(s, later), later); !ok || err != nil {
			t.Errorf("%s with the new key: %v %v", p, ok, err)
		}
		if _, err := auth.CheckCode(ctx, d, oldBox, p, "123456", later); !errors.Is(err, totp.ErrOtherKey) {
			t.Errorf("%s with the old key: %v", p, err)
		}
	}
}
