-- NOT-9: a send that failed for good is alerted once; alerted_at marks
-- the failed outbox items an alert already names.
ALTER TABLE outbox ADD COLUMN alerted_at TEXT;

-- NFR-10: alerts are emailed to the administrators in a daily digest;
-- emailed_at marks those a digest has already listed.
ALTER TABLE alerts ADD COLUMN emailed_at TEXT;
