-- Open positions being offered in tiers (CRC-3 to CRC-6, CRC-10). One
-- row each time a position opens; at most one open row per position.
-- tier: 1 standby; 2 on-duty deacons (morning) or REs (evening); 3
-- off-duty deacons (morning). next_at is when the next tier is due, NULL
-- once there is none. Deleted with the service (REC-2).
CREATE TABLE openings (
    id              INTEGER PRIMARY KEY,
    assignment_id   INTEGER NOT NULL REFERENCES assignments (id) ON DELETE CASCADE,
    service_id      INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    opened_at       TEXT    NOT NULL,
    -- Who released it, so he isn't offered it back; NULL when it was
    -- vacant at publishing.
    released_by     INTEGER REFERENCES officers (id) ON DELETE SET NULL,
    tier            INTEGER NOT NULL CHECK (tier BETWEEN 1 AND 3),
    tier_started_at TEXT    NOT NULL,
    next_at         TEXT,
    -- open → filled (claimed, CRC-8) or closed (frozen at the deadline,
    -- or the position changed some other way).
    status          TEXT    NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'filled', 'closed')),
    closed_at       TEXT,
    note            TEXT
) STRICT;

CREATE UNIQUE INDEX openings_one_open ON openings (assignment_id) WHERE status = 'open';
CREATE INDEX openings_due ON openings (status, next_at);
CREATE INDEX openings_service ON openings (service_id);

-- Who has been offered each opening, so nobody is offered it twice.
CREATE TABLE offers (
    id         INTEGER PRIMARY KEY,
    opening_id INTEGER NOT NULL REFERENCES openings (id) ON DELETE CASCADE,
    officer_id INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    tier       INTEGER NOT NULL CHECK (tier BETWEEN 1 AND 3),
    offered_at TEXT    NOT NULL,
    UNIQUE (opening_id, officer_id)
) STRICT;

CREATE INDEX offers_officer ON offers (officer_id);
