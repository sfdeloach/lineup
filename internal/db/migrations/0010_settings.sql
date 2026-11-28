-- Settings the administrator can change without a restart (CAL-8,
-- NFR-9): scheduled-send offsets and times of day, and the pause switch.
-- A missing row means the default built into the code (internal/settings),
-- so no rows are inserted here.
CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_by TEXT NOT NULL
) STRICT;
