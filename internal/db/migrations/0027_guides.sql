-- Position guides (GEN-9): the administrator's edits to each guide part.
-- A part with no row has the invented default written in code
-- (internal/guide), so a fresh database needs no setup. Keys are a
-- shared part (morning-stack, morning-10, evening, standby) or a
-- position code (L1 … W10, LT … WC); internal/guide checks them.
CREATE TABLE guides (
    key        TEXT PRIMARY KEY,
    body       TEXT NOT NULL CHECK (length(body) > 0),
    updated_at TEXT NOT NULL,
    updated_by TEXT NOT NULL
) STRICT;

-- The audit log also covers position guides (ACC-8), without their text.
-- SQLite can't change a CHECK in place, so the table is rebuilt with its
-- rows kept.
CREATE TABLE audit_log_new (
    id           INTEGER PRIMARY KEY,
    at           TEXT    NOT NULL,
    -- Who made the change: officer:N, staff:N, cli, admin-ui or system.
    actor        TEXT    NOT NULL CHECK (length(actor) > 0),
    -- Whom he acted for, when not himself (set once there is sign-in).
    on_behalf_of TEXT,
    subject_kind TEXT    NOT NULL
                 CHECK (subject_kind IN ('officer', 'staff', 'role', 'day_of_lead', 'setting',
                                         'roster', 'calendar', 'evening', 'rotation', 'guide')),
    subject_id   INTEGER,
    subject_name TEXT    NOT NULL,
    action       TEXT    NOT NULL CHECK (length(action) > 0),
    detail       TEXT    NOT NULL DEFAULT ''
) STRICT;

INSERT INTO audit_log_new (id, at, actor, on_behalf_of, subject_kind, subject_id, subject_name, action, detail)
SELECT id, at, actor, on_behalf_of, subject_kind, subject_id, subject_name, action, detail FROM audit_log;

DROP TABLE audit_log;
ALTER TABLE audit_log_new RENAME TO audit_log;
CREATE INDEX audit_log_at ON audit_log (at);
