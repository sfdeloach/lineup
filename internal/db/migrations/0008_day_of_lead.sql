-- The day-of lead (DAY-1): one default man, changeable service by
-- service. A service's own lead, when set, overrides the default; the
-- effective lead is worked out when read, so changing the default moves
-- every service that has no lead of its own.
CREATE TABLE day_of_lead_default (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    officer_id INTEGER NOT NULL REFERENCES officers (id)
) STRICT;

ALTER TABLE services ADD COLUMN day_of_lead_id INTEGER
    REFERENCES officers (id) ON DELETE SET NULL;

-- The lead is an active officer when he is set.
CREATE TRIGGER day_of_lead_default_insert BEFORE INSERT ON day_of_lead_default
BEGIN
    SELECT RAISE(ABORT, 'day-of lead: must be an active officer')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND active = 1);
END;

CREATE TRIGGER day_of_lead_default_update BEFORE UPDATE ON day_of_lead_default
BEGIN
    SELECT RAISE(ABORT, 'day-of lead: must be an active officer')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND active = 1);
END;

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
