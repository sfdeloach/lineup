-- The six evening positions (SPEC §1.4): transept, side and center on
-- Lakeside and Wayside. They have no number and no fixed trays; the spot
-- names them. Codes are side + spot initial: LT, LS, LC, WT, WS, WC.
ALTER TABLE positions ADD COLUMN spot TEXT CHECK (spot IS NULL OR spot IN ('transept', 'side', 'center'));

INSERT INTO positions (format, code, side, number, bread, wine, sort, spot) VALUES
    ('evening', 'LT', 'L', NULL, 0, 0, 21, 'transept'),
    ('evening', 'LS', 'L', NULL, 0, 0, 22, 'side'),
    ('evening', 'LC', 'L', NULL, 0, 0, 23, 'center'),
    ('evening', 'WT', 'W', NULL, 0, 0, 24, 'transept'),
    ('evening', 'WS', 'W', NULL, 0, 0, 25, 'side'),
    ('evening', 'WC', 'W', NULL, 0, 0, 26, 'center');

-- TEs never serve morning positions (OFF-4) and, in the evening, serve
-- Lakeside only (EVE-2). REs serve anywhere; deacons are placed in the
-- evening only by the administrator's override (CRC-4).
CREATE TRIGGER assignments_te_insert BEFORE INSERT ON assignments
WHEN NEW.officer_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'assignment: a TE serves only evening Lakeside positions')
    WHERE EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office = 'TE')
      AND NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'evening' AND side = 'L');
END;

CREATE TRIGGER assignments_te_update BEFORE UPDATE OF officer_id, position_id ON assignments
WHEN NEW.officer_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'assignment: a TE serves only evening Lakeside positions')
    WHERE EXISTS (SELECT 1 FROM officers WHERE id = NEW.officer_id AND office = 'TE')
      AND NOT EXISTS (SELECT 1 FROM positions WHERE id = NEW.position_id AND format = 'evening' AND side = 'L');
END;
