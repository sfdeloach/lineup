-- Serving positions and their tray counts (GEN-8, SPEC §1.3).
-- Morning format: numbers 1–10 on Lakeside (L) and Wayside (W).
-- Codes are side + number: L1 … L10, W1 … W10.
CREATE TABLE positions (
    id      INTEGER PRIMARY KEY,
    format  TEXT    NOT NULL CHECK (format IN ('morning', 'evening')),
    code    TEXT    NOT NULL UNIQUE,
    side    TEXT    NOT NULL CHECK (side IN ('L', 'W')),
    number  INTEGER CHECK (number BETWEEN 1 AND 10),
    bread   INTEGER NOT NULL DEFAULT 0 CHECK (bread >= 0),
    wine    INTEGER NOT NULL DEFAULT 0 CHECK (wine >= 0),
    sort    INTEGER NOT NULL,
    UNIQUE (format, side, number),
    CHECK (format <> 'morning' OR number IS NOT NULL)
) STRICT;

-- Tray counts, the same on both sides:
--   1–2   1 bread / 2 wine
--   3–5   1 bread / 1 wine
--   6–9   2 bread / 2 wine
--   10    1 bread / 1 wine
WITH
    n(number, bread, wine) AS (VALUES
        (1, 1, 2), (2, 1, 2),
        (3, 1, 1), (4, 1, 1), (5, 1, 1),
        (6, 2, 2), (7, 2, 2), (8, 2, 2), (9, 2, 2),
        (10, 1, 1)),
    s(side, base) AS (VALUES ('L', 0), ('W', 10))
INSERT INTO positions (format, code, side, number, bread, wine, sort)
SELECT 'morning', s.side || n.number, s.side, n.number, n.bread, n.wine, s.base + n.number
FROM s CROSS JOIN n;
