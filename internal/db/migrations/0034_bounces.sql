-- NOT-9: Amazon SES reports, through SNS, messages it accepted that later
-- bounced or were marked as spam. The report is kept on the outbox row it
-- names (found by the SES message ID), and alerted like a failed send.
--   bounce       a permanent bounce: the address refuses mail
--   soft-bounce  a transient or undetermined bounce: this message only
--   complaint    the recipient marked it as spam
ALTER TABLE outbox ADD COLUMN report TEXT CHECK (report IN ('bounce', 'soft-bounce', 'complaint'));
ALTER TABLE outbox ADD COLUMN reported_at TEXT;
CREATE INDEX outbox_provider_message_id ON outbox (provider_message_id);

-- A permanent bounce or a complaint stops email to the person: later
-- messages fail without being sent, and are alerted. It is cleared when
-- the email address changes (including when REC-3 deletes it), or when
-- the administrator resumes email on the person's page.
ALTER TABLE officers ADD COLUMN email_stopped TEXT CHECK (email_stopped IN ('bounce', 'complaint'));
ALTER TABLE officers ADD COLUMN email_stopped_at TEXT;
ALTER TABLE staff ADD COLUMN email_stopped TEXT CHECK (email_stopped IN ('bounce', 'complaint'));
ALTER TABLE staff ADD COLUMN email_stopped_at TEXT;

CREATE TRIGGER officers_email_stopped_clear AFTER UPDATE OF email ON officers
WHEN lower(NEW.email) IS NOT lower(OLD.email) AND OLD.email_stopped IS NOT NULL
BEGIN
    UPDATE officers SET email_stopped = NULL, email_stopped_at = NULL WHERE id = NEW.id;
END;

CREATE TRIGGER staff_email_stopped_clear AFTER UPDATE OF email ON staff
WHEN lower(NEW.email) IS NOT lower(OLD.email) AND OLD.email_stopped IS NOT NULL
BEGIN
    UPDATE staff SET email_stopped = NULL, email_stopped_at = NULL WHERE id = NEW.id;
END;
