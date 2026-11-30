-- The evening rotation order (EVE-3 to EVE-5): one place per RE, lowest
-- first. It is the one thing Lineup keeps permanently (REC-2). A row stays
-- when the man is deactivated or changes office, so a returning RE keeps
-- his old place; inactive men and non-REs are skipped when picking. An
-- active RE with no row yet counts as at the back, and gets his row there
-- the next time the order is written.
CREATE TABLE rotation (
    officer_id INTEGER PRIMARY KEY REFERENCES officers (id) ON DELETE CASCADE,
    place      INTEGER NOT NULL UNIQUE
) STRICT;

CREATE TRIGGER rotation_re BEFORE INSERT ON rotation
BEGIN
    SELECT RAISE(ABORT, 'rotation: only REs are in the rotation order')
    WHERE NOT EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office = 'RE');
END;

-- When the REs serving an evening service were moved to the back of the
-- order, at its start (EVE-4); NULL until then, so it happens once.
ALTER TABLE services ADD COLUMN rotated_at TEXT;
