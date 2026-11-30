-- Standby volunteers, service by service (STB-1), in sign-up order
-- (STB-6). Deleted with the service (REC-2). The cap (STB-3) is checked
-- in the write transaction that adds a man (internal/standby).
CREATE TABLE standby (
    id         INTEGER PRIMARY KEY,
    service_id INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    officer_id INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    joined_at  TEXT    NOT NULL,
    UNIQUE (service_id, officer_id)
) STRICT;

CREATE INDEX standby_officer ON standby (officer_id);

-- Who may stand by (STB-1, OFF-2, OFF-4, OFF-9): active officers only;
-- morning: REs and deacons; evening: REs only. Staff can't appear at all,
-- since officer_id references officers.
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
