-- The audit log (ACC-8): changes to people, roles, the day-of lead and
-- settings (rosters and the calendar join it when their screens come).
-- It records who and what by ID and name, never contact details: an
-- email or mobile change is noted as changed, without the values.
-- Changes to a lineup are kept with the lineup instead (REC-2).
-- Entries older than the audit_months setting are deleted daily.
CREATE TABLE audit_log (
    id           INTEGER PRIMARY KEY,
    at           TEXT    NOT NULL,
    -- Who made the change: officer:N, staff:N, cli, admin-ui or system.
    actor        TEXT    NOT NULL CHECK (length(actor) > 0),
    -- Whom he acted for, when not himself (set once there is sign-in).
    on_behalf_of TEXT,
    subject_kind TEXT    NOT NULL
                 CHECK (subject_kind IN ('officer', 'staff', 'role', 'day_of_lead', 'setting')),
    subject_id   INTEGER,
    subject_name TEXT    NOT NULL,
    action       TEXT    NOT NULL CHECK (length(action) > 0),
    detail       TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX audit_log_at ON audit_log (at);
