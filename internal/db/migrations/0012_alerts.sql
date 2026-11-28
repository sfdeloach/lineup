-- Alerts for the administrator, shown in the app (NFR-7, NFR-10): missed
-- or late scheduled runs and job failures. One alert per cause (key).
-- Messages name services and jobs, never contact details (ACC-7).
CREATE TABLE alerts (
    id              INTEGER PRIMARY KEY,
    key             TEXT NOT NULL UNIQUE,
    kind            TEXT NOT NULL,
    message         TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    acknowledged_at TEXT,
    acknowledged_by TEXT
) STRICT;
