-- 1860 down: the kept maximum validity goes, and so do the notes (lossy);
-- the readings' CHECK is 1850's again.
ALTER TABLE agencies DROP COLUMN ssh_max_validity_kept;

CREATE TABLE scope_host_readings_1850 (
    scope_id  TEXT NOT NULL REFERENCES scopes(id) ON DELETE CASCADE,
    host      TEXT NOT NULL,
    kind      TEXT NOT NULL CHECK (kind IN ('fips', 'break_glass', 'retire', 'retired_key')),
    subject   TEXT NOT NULL DEFAULT '',
    state     TEXT NOT NULL,
    detail    TEXT,
    run_id    TEXT,
    at        TEXT NOT NULL,
    PRIMARY KEY (scope_id, host, kind, subject)
);
INSERT INTO scope_host_readings_1850 (scope_id, host, kind, subject, state, detail, run_id, at)
SELECT scope_id, host, kind, subject, state, detail, run_id, at FROM scope_host_readings WHERE kind <> 'note';
DROP TABLE scope_host_readings;
ALTER TABLE scope_host_readings_1850 RENAME TO scope_host_readings;

-- The notice 1860's notes raise means nothing to a binary before it.
DELETE FROM notices WHERE kind = 'revoked_keys_not_applied';
