-- Roles as data (ACC-3). A grant gives one role to one person, an
-- officer or a staff member. Permission checks test the role, never a
-- specific person. Officer and office (TE, RE, deacon) come from the
-- officer record and aren't granted.
CREATE TABLE role_grants (
    id         INTEGER PRIMARY KEY,
    role       TEXT    NOT NULL CHECK (role IN ('admin', 'viewer')),
    officer_id INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id   INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    granted_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    granted_by TEXT    NOT NULL,
    -- Exactly one holder.
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL)),
    -- Viewers are staff, never officers (OFF-9).
    CHECK (role <> 'viewer' OR staff_id IS NOT NULL),
    UNIQUE (role, officer_id),
    UNIQUE (role, staff_id)
) STRICT;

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
