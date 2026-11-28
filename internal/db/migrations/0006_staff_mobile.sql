-- Officers' mobile numbers (OFF-1), and staff: people who use Lineup but
-- aren't officers, such as viewers and a non-officer administrator
-- (SPEC §4, NFR-4). Staff hold only a name, email and active flag.

-- E.164: '+' and 8 to 15 digits, the first not zero. Checked and
-- normalized on entry by the officer package.
ALTER TABLE officers ADD COLUMN mobile TEXT CHECK (
    mobile IS NULL OR (
        mobile GLOB '+[1-9]*'
        AND length(mobile) BETWEEN 9 AND 16
        AND substr(mobile, 2) NOT GLOB '*[^0-9]*'));

CREATE TABLE staff (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    email      TEXT    NOT NULL UNIQUE COLLATE NOCASE CHECK (email LIKE '_%@_%._%'),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
) STRICT;

-- An email address belongs to one person across officers and staff, so
-- a sign-in link (ACC-4) always resolves to exactly one person.
CREATE TRIGGER officer_email_unique_insert BEFORE INSERT ON officers
BEGIN
    SELECT RAISE(ABORT, 'email: already used by a staff member')
    WHERE EXISTS (SELECT 1 FROM staff WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER officer_email_unique_update BEFORE UPDATE OF email ON officers
BEGIN
    SELECT RAISE(ABORT, 'email: already used by a staff member')
    WHERE EXISTS (SELECT 1 FROM staff WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER staff_email_unique_insert BEFORE INSERT ON staff
BEGIN
    SELECT RAISE(ABORT, 'email: already used by an officer')
    WHERE EXISTS (SELECT 1 FROM officers WHERE email = NEW.email COLLATE NOCASE);
END;

CREATE TRIGGER staff_email_unique_update BEFORE UPDATE OF email ON staff
BEGIN
    SELECT RAISE(ABORT, 'email: already used by an officer')
    WHERE EXISTS (SELECT 1 FROM officers WHERE email = NEW.email COLLATE NOCASE);
END;
