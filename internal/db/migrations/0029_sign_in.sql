-- Sign-in (ACC-4, ACC-9). Stage 7.
--
-- A sign-in link is a row from the moment it is asked for, so asking
-- too often can be counted (at most 3 in 15 minutes per person). Its
-- token is made when the email is sent, and only its SHA-256 hash is
-- kept; it works once, for 15 minutes from sending. next is the local
-- path to go to after signing in. AUTOINCREMENT: an ID is never used
-- again after old rows are pruned, as it names the link's email in the
-- outbox (send key sign-in:ID), where a reused key would be dropped.
CREATE TABLE sign_in_links (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   BLOB    UNIQUE CHECK (token_hash IS NULL OR length(token_hash) = 32),
    officer_id   INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id     INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    next         TEXT    NOT NULL DEFAULT '' CHECK (next = '' OR (next GLOB '/*' AND next NOT GLOB '//*')),
    created_at   TEXT    NOT NULL,
    expires_at   TEXT,   -- set when the email is sent
    used_at      TEXT,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL)),
    CHECK ((token_hash IS NULL) = (expires_at IS NULL))
) STRICT;

CREATE INDEX sign_in_links_officer ON sign_in_links (officer_id, created_at);
CREATE INDEX sign_in_links_staff ON sign_in_links (staff_id, created_at);

-- A signed-in session. The cookie holds a random ID; only its SHA-256
-- hash is kept. A session ends when idle too long, at expires_at (its
-- absolute end), when signed out, or when the person is deactivated or
-- loses the administrator role. mfa_at is when the person passed the
-- authenticator-app step (ACC-6); administrator pages need it. No IP
-- address or browser details are kept (NFR-4).
CREATE TABLE sessions (
    id           INTEGER PRIMARY KEY,
    token_hash   BLOB    NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    officer_id   INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id     INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    created_at   TEXT    NOT NULL,
    last_seen_at TEXT    NOT NULL,
    expires_at   TEXT    NOT NULL,
    mfa_at       TEXT,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL))
) STRICT;

CREATE INDEX sessions_officer ON sessions (officer_id);
CREATE INDEX sessions_staff ON sessions (staff_id);
