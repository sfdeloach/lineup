-- Services and their lineups (GEN-1, CRC-1).
CREATE TABLE services (
    id          INTEGER PRIMARY KEY,
    date        TEXT    NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    format      TEXT    NOT NULL CHECK (format IN ('morning', 'evening')),
    service_no  INTEGER NOT NULL CHECK (service_no >= 1),
    -- The deacon team for the month of the actual service date (CAL-6).
    deacon_team TEXT    NOT NULL CHECK (deacon_team IN ('A', 'B')),
    status      TEXT    NOT NULL DEFAULT 'draft'
                        CHECK (status IN ('draft', 'published', 'cancelled')),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE (date, format, service_no)
) STRICT;

-- One row per position per service. State (CRC-1): assigned
-- (unconfirmed), confirmed, open or cancelled.
CREATE TABLE assignments (
    id          INTEGER PRIMARY KEY,
    service_id  INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    position_id INTEGER NOT NULL REFERENCES positions (id),
    officer_id  INTEGER REFERENCES officers (id),
    state       TEXT    NOT NULL CHECK (state IN ('assigned', 'confirmed', 'open', 'cancelled')),
    updated_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_by  TEXT    NOT NULL,
    UNIQUE (service_id, position_id),
    -- No man twice in one service (OFF-5). NULLs (open positions) don't clash.
    UNIQUE (service_id, officer_id),
    CHECK (state <> 'open' OR officer_id IS NULL),
    CHECK (state NOT IN ('assigned', 'confirmed') OR officer_id IS NOT NULL)
) STRICT;

CREATE INDEX assignments_officer ON assignments (officer_id);

-- Who changed each assignment and when (CRC-1). Deleted with the
-- service, so it never outlives the lineup (REC-2).
CREATE TABLE assignment_events (
    id            INTEGER PRIMARY KEY,
    assignment_id INTEGER NOT NULL REFERENCES assignments (id) ON DELETE CASCADE,
    from_state    TEXT,
    to_state      TEXT    NOT NULL,
    officer_id    INTEGER REFERENCES officers (id) ON DELETE SET NULL,
    actor         TEXT    NOT NULL,
    at            TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
) STRICT;

CREATE INDEX assignment_events_assignment ON assignment_events (assignment_id);
