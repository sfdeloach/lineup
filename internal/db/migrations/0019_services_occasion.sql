-- lineup:foreign-keys-off
-- Services gain the calendar occasion they were generated for, and a
-- cancelled service no longer holds its date (CAL-3, CAL-5): a service
-- moved away and back, or cancelled and added again, can be generated
-- anew while the cancelled one stays on record until it is deleted.
--
-- SQLite can't drop a UNIQUE constraint in place, and services is a
-- parent table, so it is rebuilt with foreign keys off (the marker on
-- the first line). Migrate checks every foreign key before committing.
CREATE TABLE services_new (
    id             INTEGER PRIMARY KEY,
    date           TEXT    NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    format         TEXT    NOT NULL CHECK (format IN ('morning', 'evening')),
    service_no     INTEGER NOT NULL CHECK (service_no >= 1),
    -- The deacon team for the month of the actual service date (CAL-6).
    deacon_team    TEXT    NOT NULL CHECK (deacon_team IN ('A', 'B')),
    status         TEXT    NOT NULL DEFAULT 'draft'
                           CHECK (status IN ('draft', 'published', 'cancelled')),
    created_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    -- Local start time (America/New_York, CAL-7), e.g. '09:30'.
    start_time     TEXT    CHECK (start_time IS NULL OR start_time GLOB '[0-2][0-9]:[0-5][0-9]'),
    day_of_lead_id INTEGER REFERENCES officers (id) ON DELETE SET NULL,
    frozen_at      TEXT,
    -- The calendar occasion it was generated for: a rule key such as
    -- 2027-01-morning, or added-N. NULL for services made by hand from
    -- the command line.
    occasion       TEXT
) STRICT;

INSERT INTO services_new (id, date, format, service_no, deacon_team, status, created_at,
                          start_time, day_of_lead_id, frozen_at)
SELECT id, date, format, service_no, deacon_team, status, created_at, start_time, day_of_lead_id, frozen_at
FROM services;

-- standby_eligible (0014) reads services, so it goes while the table is
-- swapped and comes back unchanged.
DROP TRIGGER standby_eligible;
DROP TABLE services;
ALTER TABLE services_new RENAME TO services;

-- One live service per date, format and service number.
CREATE UNIQUE INDEX services_slot ON services (date, format, service_no) WHERE status <> 'cancelled';
CREATE INDEX services_occasion ON services (occasion);

CREATE TRIGGER services_day_of_lead BEFORE UPDATE OF day_of_lead_id ON services
WHEN NEW.day_of_lead_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'day-of lead: must be an active officer')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.day_of_lead_id AND active = 1);
END;

CREATE TRIGGER services_day_of_lead_insert BEFORE INSERT ON services
WHEN NEW.day_of_lead_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'day-of lead: must be an active officer')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.day_of_lead_id AND active = 1);
END;

CREATE TRIGGER standby_eligible BEFORE INSERT ON standby
BEGIN
    SELECT RAISE(ABORT, 'standby: officer must be active')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND active = 1);
    SELECT RAISE(ABORT, 'standby: morning standby is for REs and deacons')
    WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND format = 'morning')
      AND EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office = 'TE');
    SELECT RAISE(ABORT, 'standby: evening standby is for REs only')
    WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND format = 'evening')
      AND EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office <> 'RE');
END;
