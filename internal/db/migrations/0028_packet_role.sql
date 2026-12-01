-- The fallback packet's mailbox (NFR-13) is a staff record holding the
-- packet role. SQLite can't change a CHECK in place, so role_grants is
-- rebuilt with its rows kept. Nothing references it, but its view and
-- the last-administrator triggers (ACC-3) do, so they are dropped first
-- and created again exactly as in 0007.
DROP TRIGGER officers_last_admin_deactivate;
DROP TRIGGER officers_last_admin_delete;
DROP TRIGGER staff_last_admin_deactivate;
DROP TRIGGER staff_last_admin_delete;
DROP VIEW active_admins;

CREATE TABLE role_grants_new (
    id         INTEGER PRIMARY KEY,
    role       TEXT    NOT NULL CHECK (role IN ('admin', 'viewer', 'packet')),
    officer_id INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id   INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    granted_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    granted_by TEXT    NOT NULL,
    -- Exactly one holder.
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL)),
    -- Viewers are staff, never officers (OFF-9).
    CHECK (role <> 'viewer' OR staff_id IS NOT NULL),
    -- The packet mailbox is a staff record, never an officer (NFR-13).
    CHECK (role <> 'packet' OR staff_id IS NOT NULL),
    UNIQUE (role, officer_id),
    UNIQUE (role, staff_id)
) STRICT;

INSERT INTO role_grants_new (id, role, officer_id, staff_id, granted_at, granted_by)
SELECT id, role, officer_id, staff_id, granted_at, granted_by FROM role_grants;

DROP TABLE role_grants;
ALTER TABLE role_grants_new RENAME TO role_grants;

CREATE INDEX role_grants_officer ON role_grants (officer_id);
CREATE INDEX role_grants_staff ON role_grants (staff_id);

-- Active administrators: admin grants whose holder is active.
CREATE VIEW active_admins AS
SELECT g.id, g.officer_id, g.staff_id
FROM role_grants g
LEFT JOIN officers o ON o.id = g.officer_id
LEFT JOIN staff s ON s.id = g.staff_id
WHERE g.role = 'admin' AND coalesce(o.active, s.active) = 1;

-- Grants are added and removed, never edited.
CREATE TRIGGER role_grants_no_update BEFORE UPDATE ON role_grants
BEGIN
    SELECT RAISE(ABORT, 'roles: grants cannot be changed; revoke and grant instead');
END;

-- The last active administrator can't be removed (ACC-3): not by
-- revoking his grant, deactivating him, or deleting him. A database
-- with no administrators yet (before enrollment) is allowed.
CREATE TRIGGER role_grants_last_admin BEFORE DELETE ON role_grants
WHEN OLD.role = 'admin' AND OLD.id IN (SELECT id FROM active_admins)
BEGIN
    SELECT RAISE(ABORT, 'roles: the last administrator can''t be removed')
    WHERE NOT EXISTS (SELECT 1 FROM active_admins WHERE id <> OLD.id);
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
