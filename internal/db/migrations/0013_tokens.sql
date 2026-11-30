-- Link tokens for release and claim (ACC-5, CRC-8, STB-1, STB-2). Claim
-- links are tied to a position, like confirm and release; standby
-- sign-up and withdraw links are tied to a service only. Every token now
-- names its service, so a service's links can be found and switched off
-- together. Nothing references action_tokens, so it is rebuilt in place,
-- keeping every row and id.
CREATE TABLE action_tokens_new (
    id            INTEGER PRIMARY KEY,
    token_hash    BLOB    NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    service_id    INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    assignment_id INTEGER REFERENCES assignments (id) ON DELETE CASCADE,
    officer_id    INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    action        TEXT    NOT NULL CHECK (action IN
                          ('confirm', 'release', 'claim', 'standby-join', 'standby-withdraw')),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    expires_at    TEXT    NOT NULL,
    used_at       TEXT,
    revoked_at    TEXT,
    -- A position's actions name the position; standby actions don't.
    CHECK ((action IN ('confirm', 'release', 'claim')) = (assignment_id IS NOT NULL))
) STRICT;

INSERT INTO action_tokens_new (id, token_hash, service_id, assignment_id, officer_id, action,
                               created_at, expires_at, used_at, revoked_at)
SELECT t.id, t.token_hash, a.service_id, t.assignment_id, t.officer_id, t.action,
       t.created_at, t.expires_at, t.used_at, t.revoked_at
FROM action_tokens t JOIN assignments a ON a.id = t.assignment_id;

DROP TABLE action_tokens;
ALTER TABLE action_tokens_new RENAME TO action_tokens;

CREATE INDEX action_tokens_assignment ON action_tokens (assignment_id);
CREATE INDEX action_tokens_service ON action_tokens (service_id, officer_id);

-- A position's token belongs to that position's service.
CREATE TRIGGER action_tokens_service_match BEFORE INSERT ON action_tokens
WHEN NEW.assignment_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'action token: assignment is not in this service')
    WHERE NOT EXISTS (SELECT 1 FROM assignments
                      WHERE id = NEW.assignment_id AND service_id = NEW.service_id);
END;
