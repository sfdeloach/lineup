-- When more than three TEs serve an evening service (only with a guest
-- preacher), the administrator chooses which one doesn't serve (EVE-9).
-- NULL until he chooses; the last by name stands down until then.
ALTER TABLE evening_entries ADD COLUMN stands_down INTEGER REFERENCES officers (id);
