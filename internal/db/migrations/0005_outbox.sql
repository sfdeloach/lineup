-- Every outgoing message passes through the outbox (NOT-13). A row holds
-- the notice to send, not its rendered text: messages carry live action
-- links, and tokens are stored only as hashes (ACC-5), so a message is
-- rendered (and its tokens issued) at send time.
CREATE TABLE outbox (
    id                  INTEGER PRIMARY KEY,
    -- Unique per notice per recipient, so nothing is queued twice (NFR-7).
    send_key            TEXT    NOT NULL UNIQUE,
    channel             TEXT    NOT NULL CHECK (channel IN ('email')),
    kind                TEXT    NOT NULL,
    -- One recipient per message (NOT-6).
    officer_id          INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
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
    sent_at             TEXT
) STRICT;

CREATE INDEX outbox_due ON outbox (status, next_attempt_at);
