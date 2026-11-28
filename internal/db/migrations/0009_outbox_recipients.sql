-- Outbox recipients can be any person, an officer or a staff member, so
-- administrators, viewers and the day-of lead can be sent notices
-- (NOT-3, NOT-11, CRC-7). Still exactly one recipient per message
-- (NOT-6). Nothing references the outbox, so it is rebuilt in place.
CREATE TABLE outbox_new (
    id                  INTEGER PRIMARY KEY,
    -- Unique per notice per recipient, so nothing is queued twice (NFR-7).
    send_key            TEXT    NOT NULL UNIQUE,
    channel             TEXT    NOT NULL CHECK (channel IN ('email')),
    kind                TEXT    NOT NULL,
    -- One recipient per message (NOT-6): an officer or a staff member.
    officer_id          INTEGER REFERENCES officers (id) ON DELETE CASCADE,
    staff_id            INTEGER REFERENCES staff (id) ON DELETE CASCADE,
    payload             TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(payload)),
    -- queued → sending → sent; or back to queued to retry; or failed;
    -- or skipped when the notice no longer applies.
    status              TEXT    NOT NULL DEFAULT 'queued'
                                CHECK (status IN ('queued', 'sending', 'sent', 'failed', 'skipped')),
    attempts            INTEGER NOT NULL DEFAULT 0,
    next_attempt_at     TEXT    NOT NULL,
    last_error          TEXT,
    provider_message_id TEXT,
    created_at          TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    sent_at             TEXT,
    CHECK ((officer_id IS NULL) <> (staff_id IS NULL))
) STRICT;

INSERT INTO outbox_new (id, send_key, channel, kind, officer_id, payload, status, attempts,
                        next_attempt_at, last_error, provider_message_id, created_at, sent_at)
SELECT id, send_key, channel, kind, officer_id, payload, status, attempts,
       next_attempt_at, last_error, provider_message_id, created_at, sent_at
FROM outbox;

DROP TABLE outbox;
ALTER TABLE outbox_new RENAME TO outbox;

CREATE INDEX outbox_due ON outbox (status, next_attempt_at);
CREATE INDEX outbox_officer ON outbox (officer_id);
CREATE INDEX outbox_staff ON outbox (staff_id);
