-- Standing unavailability (OFF-7, GEN-2): an RE or deacon who can't serve
-- some services over a range of dates. A single service is a one-day
-- range. Entered by the administrator; no reason is kept (NFR-4). Each
-- entry is deleted the day after it ends; the audit log records its
-- adding and removal (ACC-8).
CREATE TABLE unavailability (
    id         INTEGER PRIMARY KEY,
    officer_id INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    from_date  TEXT    NOT NULL CHECK (from_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    to_date    TEXT    NOT NULL CHECK (to_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    -- Which services it covers: 1st and 2nd morning service, and evening
    -- (3rd Sunday evening and Maundy Thursday).
    first      INTEGER NOT NULL CHECK (first IN (0, 1)),
    second     INTEGER NOT NULL CHECK (second IN (0, 1)),
    evening    INTEGER NOT NULL CHECK (evening IN (0, 1)),
    created_at TEXT    NOT NULL,
    created_by TEXT    NOT NULL CHECK (length(created_by) > 0),
    CHECK (to_date >= from_date),
    CHECK (first + second + evening > 0)
) STRICT;

CREATE INDEX unavailability_officer ON unavailability (officer_id);
CREATE INDEX unavailability_to ON unavailability (to_date);

-- Only active REs and deacons (OFF-2, OFF-4): TEs' evening presence is
-- entered service by service (EVE-1).
CREATE TRIGGER unavailability_officer BEFORE INSERT ON unavailability
BEGIN
    SELECT RAISE(ABORT, 'unavailability: officer must be an active RE or deacon')
    WHERE NOT EXISTS (SELECT 1 FROM officers
                      WHERE id = NEW.officer_id AND active = 1 AND office IN ('RE', 'DEACON'));
END;
