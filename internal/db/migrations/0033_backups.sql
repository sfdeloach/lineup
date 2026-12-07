-- Nightly backups (NFR-3): one row per run of `lineup backup`, so a
-- failed or missing backup raises an alert (NFR-10). file is the
-- backup's base name within the backup directory; error never holds the
-- key or a path. Rows go after records_days, like the backups (REC-2).
CREATE TABLE backups (
    id          INTEGER PRIMARY KEY,
    started_at  TEXT    NOT NULL,
    finished_at TEXT    NOT NULL,
    status      TEXT    NOT NULL CHECK (status IN ('ok', 'failed')),
    file        TEXT    NOT NULL DEFAULT '',
    bytes       INTEGER NOT NULL DEFAULT 0,
    sha256      TEXT    NOT NULL DEFAULT '',
    error       TEXT    NOT NULL DEFAULT '',
    CHECK (status = 'failed' OR (file <> '' AND sha256 <> ''))
) STRICT;

CREATE INDEX backups_finished ON backups (status, finished_at);
