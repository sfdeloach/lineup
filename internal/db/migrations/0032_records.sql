-- lineup:foreign-keys-off
-- Records (REC-3): a person who leaves (is deactivated) has his email
-- and mobile deleted records_days after deactivation, keeping his name,
-- office and rotation place (EVE-5). So email becomes nullable, but only
-- while inactive, and officers and staff record when they were
-- deactivated and when their contact details were deleted. People
-- already inactive count from now.
--
-- SQLite can't drop NOT NULL in place, and both are parent tables, so
-- they are rebuilt with foreign keys off (the marker on the first
-- line). legacy_alter_table keeps the rename from re-parsing the
-- triggers and the view on other tables that name officers or staff:
-- they refer to the tables by name and work unchanged. The triggers on
-- the two tables themselves go with them and are created again below.
PRAGMA legacy_alter_table = ON;

CREATE TABLE officers_new (
    id                 INTEGER PRIMARY KEY,
    name               TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    office             TEXT    NOT NULL CHECK (office IN ('TE', 'RE', 'DEACON')),
    team               TEXT    CHECK (team IN ('A', 'B')),
    active             INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    email              TEXT    UNIQUE COLLATE NOCASE CHECK (email LIKE '_%@_%._%'),
    created_at         TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    mobile             TEXT    CHECK (
        mobile IS NULL OR (
            mobile GLOB '+[1-9]*'
            AND length(mobile) BETWEEN 9 AND 16
            AND substr(mobile, 2) NOT GLOB '*[^0-9]*')),
    -- When he was last deactivated (NULL while active), and when his
    -- contact details were deleted (REC-3).
    deactivated_at     TEXT,
    contact_deleted_at TEXT,
    -- Deacons have a team; nobody else does (SPEC §5).
    CHECK ((office = 'DEACON') = (team IS NOT NULL)),
    -- An active officer can always be emailed.
    CHECK (active = 0 OR email IS NOT NULL)
) STRICT;

INSERT INTO officers_new (id, name, office, team, active, email, created_at, mobile, deactivated_at)
SELECT id, name, office, team, active, email, created_at, mobile,
       CASE WHEN active = 0 THEN strftime('%Y-%m-%dT%H:%M:%SZ', 'now') END
FROM officers;

DROP TABLE officers;
ALTER TABLE officers_new RENAME TO officers;

CREATE TABLE staff_new (
    id                 INTEGER PRIMARY KEY,
    name               TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    active             INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    email              TEXT    UNIQUE COLLATE NOCASE CHECK (email LIKE '_%@_%._%'),
    created_at         TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    deactivated_at     TEXT,
    contact_deleted_at TEXT,
    CHECK (active = 0 OR email IS NOT NULL)
) STRICT;

INSERT INTO staff_new (id, name, active, email, created_at, deactivated_at)
SELECT id, name, active, email, created_at,
       CASE WHEN active = 0 THEN strftime('%Y-%m-%dT%H:%M:%SZ', 'now') END
FROM staff;

DROP TABLE staff;
ALTER TABLE staff_new RENAME TO staff;

PRAGMA legacy_alter_table = OFF;

-- The triggers on the two tables, unchanged (0006, 0007). A NULL email
-- matches nothing, so the uniqueness triggers let it through.
CREATE TRIGGER officer_email_unique_insert BEFORE INSERT ON officers
BEGIN
    SELECT RAISE(ABORT, 'email: already used by a staff member')
    WHERE EXISTS (SELECT 1 FROM staff WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER officer_email_unique_update BEFORE UPDATE OF email ON officers
BEGIN
    SELECT RAISE(ABORT, 'email: already used by a staff member')
    WHERE EXISTS (SELECT 1 FROM staff WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER staff_email_unique_insert BEFORE INSERT ON staff
BEGIN
    SELECT RAISE(ABORT, 'email: already used by an officer')
    WHERE EXISTS (SELECT 1 FROM officers WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER staff_email_unique_update BEFORE UPDATE OF email ON staff
BEGIN
    SELECT RAISE(ABORT, 'email: already used by an officer')
    WHERE EXISTS (SELECT 1 FROM officers WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER officers_last_admin_deactivate BEFORE UPDATE OF active ON officers
WHEN OLD.active = 1 AND NEW.active = 0
     AND EXISTS (SELECT 1 FROM active_admins WHERE officer_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'roles: the last administrator can''t be removed')
    WHERE NOT EXISTS (SELECT 1 FROM active_admins WHERE officer_id IS NOT OLD.id);
END;

CREATE TRIGGER officers_last_admin_delete BEFORE DELETE ON officers
WHEN EXISTS (SELECT 1 FROM active_admins WHERE officer_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'roles: the last administrator can''t be removed')
    WHERE NOT EXISTS (SELECT 1 FROM active_admins WHERE officer_id IS NOT OLD.id);
END;

CREATE TRIGGER staff_last_admin_deactivate BEFORE UPDATE OF active ON staff
WHEN OLD.active = 1 AND NEW.active = 0
     AND EXISTS (SELECT 1 FROM active_admins WHERE staff_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'roles: the last administrator can''t be removed')
    WHERE NOT EXISTS (SELECT 1 FROM active_admins WHERE staff_id IS NOT OLD.id);
END;

CREATE TRIGGER staff_last_admin_delete BEFORE DELETE ON staff
WHEN EXISTS (SELECT 1 FROM active_admins WHERE staff_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'roles: the last administrator can''t be removed')
    WHERE NOT EXISTS (SELECT 1 FROM active_admins WHERE staff_id IS NOT OLD.id);
END;

-- deactivated_at follows active: officer.SetActive and staff.SetActive
-- set it to their clock; anything else that changes active (tests, the
-- seed) gets the database's. Reactivating clears both stamps: he has
-- contact details again.
CREATE TRIGGER officers_deactivated_insert AFTER INSERT ON officers
WHEN NEW.active = 0 AND NEW.deactivated_at IS NULL
BEGIN
    UPDATE officers SET deactivated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = NEW.id;
END;

CREATE TRIGGER officers_deactivated_update AFTER UPDATE OF active ON officers
BEGIN
    UPDATE officers SET deactivated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
    WHERE id = NEW.id AND NEW.active = 0 AND NEW.deactivated_at IS NULL;
    UPDATE officers SET deactivated_at = NULL, contact_deleted_at = NULL
    WHERE id = NEW.id AND NEW.active = 1 AND (NEW.deactivated_at IS NOT NULL OR NEW.contact_deleted_at IS NOT NULL);
END;

-- deactivated_at follows active: officer.SetActive and staff.SetActive
-- set it to their clock; anything else that changes active (tests, the
-- seed) gets the database's. Reactivating clears both stamps: he has
-- contact details again.
CREATE TRIGGER staff_deactivated_insert AFTER INSERT ON staff
WHEN NEW.active = 0 AND NEW.deactivated_at IS NULL
BEGIN
    UPDATE staff SET deactivated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = NEW.id;
END;

CREATE TRIGGER staff_deactivated_update AFTER UPDATE OF active ON staff
BEGIN
    UPDATE staff SET deactivated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
    WHERE id = NEW.id AND NEW.active = 0 AND NEW.deactivated_at IS NULL;
    UPDATE staff SET deactivated_at = NULL, contact_deleted_at = NULL
    WHERE id = NEW.id AND NEW.active = 1 AND (NEW.deactivated_at IS NOT NULL OR NEW.contact_deleted_at IS NOT NULL);
END;
