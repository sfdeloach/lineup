-- Officers (OFF-1) and the two morning base rosters (OFF-5).
-- Mobile numbers are added when a feature needs them.
CREATE TABLE officers (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    office     TEXT    NOT NULL CHECK (office IN ('TE', 'RE', 'DEACON')),
    team       TEXT    CHECK (team IN ('A', 'B')),
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    email      TEXT    NOT NULL UNIQUE COLLATE NOCASE CHECK (email LIKE '_%@_%._%'),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    -- Deacons have a team; nobody else does (SPEC §5).
    CHECK ((office = 'DEACON') = (team IS NOT NULL))
) STRICT;

-- An RE's one permanent home position, entered once; it appears in both
-- base rosters and both services (OFF-5).
CREATE TABLE re_home_positions (
    officer_id  INTEGER PRIMARY KEY REFERENCES officers (id) ON DELETE CASCADE,
    position_id INTEGER NOT NULL UNIQUE REFERENCES positions (id)
) STRICT;

-- Deacon positions, set per base roster (team) and service list (OFF-5).
-- A morning position with no RE home and no slot is vacant and
-- generates as open (OFF-6).
CREATE TABLE base_roster_slots (
    team        TEXT    NOT NULL CHECK (team IN ('A', 'B')),
    service_no  INTEGER NOT NULL CHECK (service_no IN (1, 2)),
    position_id INTEGER NOT NULL REFERENCES positions (id),
    officer_id  INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    PRIMARY KEY (team, service_no, position_id),
    -- No man twice in one service (OFF-5).
    UNIQUE (team, service_no, officer_id)
) STRICT;

-- Home positions: active REs only (OFF-2, OFF-4), morning positions
-- only, and not a position a deacon already holds in any roster.
CREATE TRIGGER re_home_check_insert BEFORE INSERT ON re_home_positions
BEGIN
    SELECT RAISE(ABORT, 'home position: officer must be an active RE')
    WHERE NOT EXISTS (SELECT 1 FROM officers
                      WHERE id = NEW.officer_id AND office = 'RE' AND active = 1);
    SELECT RAISE(ABORT, 'home position: must be a morning position')
    WHERE NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'morning');
    SELECT RAISE(ABORT, 'home position: a deacon already holds this position in a base roster')
    WHERE EXISTS (SELECT 1 FROM base_roster_slots WHERE position_id = NEW.position_id);
END;

CREATE TRIGGER re_home_check_update BEFORE UPDATE ON re_home_positions
BEGIN
    SELECT RAISE(ABORT, 'home position: officer must be an active RE')
    WHERE NOT EXISTS (SELECT 1 FROM officers
                      WHERE id = NEW.officer_id AND office = 'RE' AND active = 1);
    SELECT RAISE(ABORT, 'home position: must be a morning position')
    WHERE NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'morning');
    SELECT RAISE(ABORT, 'home position: a deacon already holds this position in a base roster')
    WHERE EXISTS (SELECT 1 FROM base_roster_slots WHERE position_id = NEW.position_id);
END;

-- Slots: active deacons only (REs use their home position; TEs never
-- serve morning positions, OFF-4), morning positions only, and not an
-- RE's home position.
CREATE TRIGGER roster_slot_check_insert BEFORE INSERT ON base_roster_slots
BEGIN
    SELECT RAISE(ABORT, 'base roster: officer must be an active deacon')
    WHERE NOT EXISTS (SELECT 1 FROM officers
                      WHERE id = NEW.officer_id AND office = 'DEACON' AND active = 1);
    SELECT RAISE(ABORT, 'base roster: must be a morning position')
    WHERE NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'morning');
    SELECT RAISE(ABORT, 'base roster: position is an RE home position')
    WHERE EXISTS (SELECT 1 FROM re_home_positions WHERE position_id = NEW.position_id);
END;

CREATE TRIGGER roster_slot_check_update BEFORE UPDATE ON base_roster_slots
BEGIN
    SELECT RAISE(ABORT, 'base roster: officer must be an active deacon')
    WHERE NOT EXISTS (SELECT 1 FROM officers
                      WHERE id = NEW.officer_id AND office = 'DEACON' AND active = 1);
    SELECT RAISE(ABORT, 'base roster: must be a morning position')
    WHERE NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'morning');
    SELECT RAISE(ABORT, 'base roster: position is an RE home position')
    WHERE EXISTS (SELECT 1 FROM re_home_positions WHERE position_id = NEW.position_id);
END;
