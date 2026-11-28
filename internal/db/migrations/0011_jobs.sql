-- Scheduled jobs (GEN-4, NOT-2, NOT-3, REC-1, NFR-7): one row per job per
-- service, planned from the settings (CAL-8). The key is unique, and a
-- job's work and its 'done' mark commit in one transaction, so a job
-- never runs twice; outbox send keys keep its messages unique too.
CREATE TABLE jobs (
    id         INTEGER PRIMARY KEY,
    key        TEXT    NOT NULL UNIQUE,              -- e.g. 'publish:svc:12'
    kind       TEXT    NOT NULL CHECK (kind IN ('publish', 'reminder', 'deadline')),
    seq        INTEGER NOT NULL,                     -- order within a service
    service_id INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    due_at     TEXT    NOT NULL,                     -- UTC
    -- pending → done; or skipped (cancelled service, or too late to be
    -- useful); or failed after repeated errors.
    status     TEXT    NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending', 'done', 'skipped', 'failed')),
    attempts   INTEGER NOT NULL DEFAULT 0,
    last_error TEXT,
    ran_at     TEXT,
    note       TEXT,
    UNIQUE (service_id, kind)
) STRICT;

CREATE INDEX jobs_due ON jobs (status, due_at);

-- When the lineup froze at the deadline (REC-1). NULL until then.
ALTER TABLE services ADD COLUMN frozen_at TEXT;
