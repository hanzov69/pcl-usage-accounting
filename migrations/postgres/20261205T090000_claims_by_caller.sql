-- A claim belongs to the caller that made it. Two extensions may each say
-- who the same print is for, and neither replaces the other's word: the
-- claim that counts is the one made by whoever the audit trail says started
-- the print.
CREATE TABLE claims_by_caller (
    kind       TEXT NOT NULL CHECK (kind IN ('job', 'command', 'device')),
    key        TEXT NOT NULL,
    subject    TEXT NOT NULL,
    claimed_by TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (kind, key, claimed_by)
);

-- A claim nobody is named for was made before the caller was asked for, and
-- can be tied to no print.
INSERT INTO claims_by_caller (kind, key, subject, claimed_by, created_at)
    SELECT kind, key, subject, claimed_by, created_at FROM claims WHERE claimed_by <> '';

DROP TABLE claims;
ALTER TABLE claims_by_caller RENAME TO claims;

CREATE INDEX claims_caller ON claims (claimed_by);
