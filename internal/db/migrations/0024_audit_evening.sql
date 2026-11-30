-- The audit log also covers evening services' preacher and TEs present
-- (EVE-1) and the rotation order (EVE-5, EVE-10) (ACC-8). SQLite can't
-- change a CHECK in place, so the table is rebuilt with its rows kept.
CREATE TABLE audit_log_new (
    id           INTEGER PRIMARY KEY,
    at           TEXT    NOT NULL,
    -- Who made the change: officer:N, staff:N, cli, admin-ui or system.
    actor        TEXT    NOT NULL CHECK (length(actor) > 0),
    -- Whom he acted for, when not himself (set once there is sign-in).
    on_behalf_of TEXT,
    subject_kind TEXT    NOT NULL
                 CHECK (subject_kind IN ('officer', 'staff', 'role', 'day_of_lead', 'setting',
                                         'roster', 'calendar', 'evening', 'rotation')),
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
