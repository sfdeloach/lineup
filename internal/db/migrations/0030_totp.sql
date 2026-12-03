-- The administrator's second sign-in step (ACC-6). Stage 7.
--
-- totp holds a person's authenticator-app secret. It is kept as is,
-- because checking a code needs it; confirmed_at is NULL while he is
-- setting up his app, until he types a first code. last_step is the
-- last 30-second step whose code was accepted, so no code works twice.
CREATE TABLE totp (
    id           INTEGER PRIMARY KEY,
    officer_id   INTEGER UNIQUE REFERENCES officers (id) ON DELETE CASCADE,
    staff_id     INTEGER UNIQUE REFERENCES staff (id) ON DELETE CASCADE,
    secret       BLOB    NOT NULL CHECK (length(secret) = 20),
    created_at   TEXT    NOT NULL,
    confirmed_at TEXT,
    last_step    INTEGER NOT NULL DEFAULT 0,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL))
) STRICT;

-- Printed recovery codes, for when the phone is lost: only their
-- SHA-256 hashes, each usable once. A new set replaces the old.
CREATE TABLE recovery_codes (
    id         INTEGER PRIMARY KEY,
    officer_id INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id   INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    code_hash  BLOB    NOT NULL UNIQUE CHECK (length(code_hash) = 32),
    created_at TEXT    NOT NULL,
    used_at    TEXT,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL))
) STRICT;

CREATE INDEX recovery_codes_officer ON recovery_codes (officer_id);
CREATE INDEX recovery_codes_staff ON recovery_codes (staff_id);

-- Wrong codes typed in a session. At five it ends, and a new sign-in
-- link is needed, so guessing needs the person's email each time.
ALTER TABLE sessions ADD COLUMN failures INTEGER NOT NULL DEFAULT 0;
