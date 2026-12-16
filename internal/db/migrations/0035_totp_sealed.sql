-- Authenticator secrets sealed at rest (ACC-6, NFR-4). Stage 7.
--
-- totp.sealed replaces totp.secret: the secret sealed with AES-256-GCM
-- and the TOTP key file (LINEUP_TOTP_KEY_FILE), bound to its holder; see
-- internal/totp/seal.go for the 57-byte layout. A migration can't seal
-- (the key isn't in the database), and Lineup had no real data yet, so
-- every app set up before this is removed with its recovery codes, and
-- sessions past the app step are sent back to it: each administrator
-- sets up his app again at his next sign-in, as after `lineup totp reset`.
DROP TABLE totp;

CREATE TABLE totp (
    id           INTEGER PRIMARY KEY,
    officer_id   INTEGER UNIQUE REFERENCES officers (id) ON DELETE CASCADE,
    staff_id     INTEGER UNIQUE REFERENCES staff (id) ON DELETE CASCADE,
    sealed       BLOB    NOT NULL CHECK (length(sealed) = 57),
    created_at   TEXT    NOT NULL,
    confirmed_at TEXT,
    last_step    INTEGER NOT NULL DEFAULT 0,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL))
) STRICT;

DELETE FROM recovery_codes;

UPDATE sessions SET mfa_at = NULL WHERE mfa_at IS NOT NULL;
