-- 1860 (2.5.8 SC5g). First (the review of SC5e, finding 6): what a setup run's helper
-- notes on a host is kept as readings, kind 'note', beside 1850's four kinds,
-- where it was only in the run's log before: subject 'revoked_keys_binary'
-- (the host's RevokedKeys is a binary KRL the setup leaves alone, so the
-- agency's revocations do not apply there), 'ca_order_broken',
-- 'fips_ed25519_skipped', 'sshd_options_set', 'principals:<login>' and 'refused:<login>'. A run
-- that sets a host up replaces that host's notes.
--
-- SQLite cannot widen a CHECK: the table is rebuilt (nothing refers to it,
-- and it has no index or trigger of its own).
CREATE TABLE scope_host_readings_1860 (
    scope_id  TEXT NOT NULL REFERENCES scopes(id) ON DELETE CASCADE,
    host      TEXT NOT NULL,
    kind      TEXT NOT NULL CHECK (kind IN ('fips', 'break_glass', 'retire', 'retired_key', 'note')),
    subject   TEXT NOT NULL DEFAULT '',
    state     TEXT NOT NULL,
    detail    TEXT,
    run_id    TEXT,
    at        TEXT NOT NULL,
    PRIMARY KEY (scope_id, host, kind, subject)
);
INSERT INTO scope_host_readings_1860 (scope_id, host, kind, subject, state, detail, run_id, at)
SELECT scope_id, host, kind, subject, state, detail, run_id, at FROM scope_host_readings;
DROP TABLE scope_host_readings;
ALTER TABLE scope_host_readings_1860 RENAME TO scope_host_readings;

-- 2.5.8 SC5g (the review of SC5, kept): an emergency retirement of the active
-- CA removes the active issuer row, which is where the agency's maximum
-- validity lives (1780). The value is kept here until the agency's next
-- active issuer is made, which starts from it instead of the default.
ALTER TABLE agencies ADD COLUMN ssh_max_validity_kept INTEGER
    CHECK (ssh_max_validity_kept IS NULL OR ssh_max_validity_kept >= 60);
