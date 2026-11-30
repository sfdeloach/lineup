-- Who preaches and which TEs are present at an evening service (EVE-1),
-- entered by the administrator. Keyed by the calendar occasion (such as
-- 2027-01-evening or added-N), so an entry survives the service being
-- moved (CAL-3). A guest preacher is recorded as a guest only; no name is
-- kept (NFR-4). Saving the form once counts as entered (GEN-5).
CREATE TABLE evening_entries (
    occasion    TEXT    PRIMARY KEY CHECK (length(occasion) > 0),
    preacher_id INTEGER REFERENCES officers (id),
    guest       INTEGER NOT NULL CHECK (guest IN (0, 1)),
    entered_at  TEXT    NOT NULL,
    entered_by  TEXT    NOT NULL CHECK (length(entered_by) > 0),
    -- Either a TE preaches or a guest does.
    CHECK (guest = (preacher_id IS NULL))
) STRICT;

-- The TEs present, the preacher among them or not; he is left out of
-- Lakeside when the lineup is built (EVE-2).
CREATE TABLE evening_tes (
    occasion   TEXT    NOT NULL REFERENCES evening_entries (occasion) ON DELETE CASCADE,
    officer_id INTEGER NOT NULL REFERENCES officers (id),
    PRIMARY KEY (occasion, officer_id)
) STRICT;

CREATE TRIGGER evening_preacher_insert BEFORE INSERT ON evening_entries
WHEN NEW.preacher_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'evening: the preacher must be an active TE')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.preacher_id AND office = 'TE' AND active = 1);
END;

CREATE TRIGGER evening_preacher_update BEFORE UPDATE OF preacher_id ON evening_entries
WHEN NEW.preacher_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'evening: the preacher must be an active TE')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.preacher_id AND office = 'TE' AND active = 1);
END;

CREATE TRIGGER evening_tes_insert BEFORE INSERT ON evening_tes
BEGIN
    SELECT RAISE(ABORT, 'evening: a TE present must be an active TE')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office = 'TE' AND active = 1);
END;
