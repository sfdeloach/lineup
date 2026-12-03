-- Check-in marks (DAY-2, DAY-5): the day-of lead or an administrator
-- marks a man "here" on the day of the service. One mark per man per
-- service, whether he holds a position or stands by, so it follows him
-- when he is moved. Marks aren't part of the lineup's history and are
-- deleted by the daily sweep after the service day.
CREATE TABLE check_ins (
    service_id INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    officer_id INTEGER NOT NULL REFERENCES officers (id) ON DELETE CASCADE,
    at         TEXT    NOT NULL,
    by         TEXT    NOT NULL,
    PRIMARY KEY (service_id, officer_id)
) STRICT;
