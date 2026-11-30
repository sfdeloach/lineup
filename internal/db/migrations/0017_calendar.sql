-- The calendar (CAL-1 to CAL-4). The default rule is code; only what
-- the administrator enters is stored: each year's Ligonier Sunday, and
-- single-date changes and additions, kept apart from the rule so they
-- survive working it out again (CAL-3).

-- Ligonier Sunday, entered each year (CAL-4).
CREATE TABLE ligonier_sundays (
    year       INTEGER PRIMARY KEY CHECK (year BETWEEN 2000 AND 2200),
    date       TEXT    NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    updated_at TEXT    NOT NULL,
    updated_by TEXT    NOT NULL,
    CHECK (substr(date, 1, 4) = printf('%04d', year))
) STRICT;

-- One row per changed rule occasion (occurrence set: moved, retimed, a
-- different number of services, or cancelled) or per added occasion
-- (occurrence NULL). times is a comma list of HH:MM start times, one per
-- service: 1 or 2 for the morning format, 1 for the evening.
CREATE TABLE calendar_changes (
    id         INTEGER PRIMARY KEY,
    occurrence TEXT    UNIQUE,
    cancelled  INTEGER NOT NULL DEFAULT 0 CHECK (cancelled IN (0, 1)),
    date       TEXT    CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    format     TEXT    CHECK (format IN ('morning', 'evening')),
    times      TEXT    CHECK (times GLOB '[0-2][0-9]:[0-5][0-9]'
                           OR times GLOB '[0-2][0-9]:[0-5][0-9],[0-2][0-9]:[0-5][0-9]'),
    updated_at TEXT    NOT NULL,
    updated_by TEXT    NOT NULL,
    -- Only a rule occasion can be cancelled; an added one is removed.
    CHECK (cancelled = 0 OR (occurrence IS NOT NULL AND date IS NULL AND format IS NULL AND times IS NULL)),
    CHECK (cancelled = 1 OR (date IS NOT NULL AND format IS NOT NULL AND times IS NOT NULL)),
    CHECK (format IS NOT 'evening' OR length(times) = 5)
) STRICT;
