-- Local start time of each service (America/New_York, CAL-7), e.g. '09:30'.
ALTER TABLE services ADD COLUMN start_time TEXT
    CHECK (start_time IS NULL OR start_time GLOB '[0-2][0-9]:[0-5][0-9]');

-- Per-action link tokens (ACC-5): one officer, one assignment, one
-- action. Only a SHA-256 hash of the token is stored. Single-use
-- (used_at), expiring (expires_at, UTC), revocable (revoked_at).
CREATE TABLE action_tokens (
    id            INTEGER PRIMARY KEY,
    token_hash    BLOB    NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    assignment_id INTEGER NOT NULL REFERENCES assignments (id) ON DELETE CASCADE,
    officer_id    INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    action        TEXT    NOT NULL CHECK (action IN ('confirm', 'release')),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    expires_at    TEXT    NOT NULL,
    used_at       TEXT,
    revoked_at    TEXT
) STRICT;

CREATE INDEX action_tokens_assignment ON action_tokens (assignment_id);
