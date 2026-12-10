-- 1850_scope_certificate_readiness (2.5.8 SC5d: SC-19 to SC-21).
--
-- What a scope knows about its hosts on the way to certificates. Each table
-- is the scope's (ON DELETE CASCADE): a rebuild of scopes must stash and
-- restore them, as 1420 does the tables that hang off scopes.

-- The scope's break-glass key (SC-21): the PUBLIC half of a key the agency
-- keeps offline, which Cronomicon never holds. One current row; a replaced
-- one is kept (replaced_at) so the next setup run removes its line.
CREATE TABLE scope_break_glass (
    scope_id     TEXT NOT NULL REFERENCES scopes(id) ON DELETE CASCADE,
    public_key   TEXT NOT NULL,
    fingerprint  TEXT NOT NULL,
    recorded_by  TEXT NOT NULL,
    recorded_at  TEXT NOT NULL,
    replaced_at  TEXT,
    PRIMARY KEY (scope_id, fingerprint)
);
CREATE UNIQUE INDEX scope_break_glass_current ON scope_break_glass(scope_id) WHERE replaced_at IS NULL;

-- Readiness (SC-19): per host and CA, what the latest certificate connection
-- test showed. The switch to certificates needs every host ready for the
-- active CA.
CREATE TABLE scope_readiness (
    scope_id        TEXT NOT NULL REFERENCES scopes(id) ON DELETE CASCADE,
    host            TEXT NOT NULL,
    ca_fingerprint  TEXT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('ready', 'does_not_trust', 'host_key_untrusted', 'behind_bastion', 'unreachable')),
    detail          TEXT,
    test_id         TEXT,
    runner_id       TEXT,
    at              TEXT NOT NULL,
    PRIMARY KEY (scope_id, host, ca_fingerprint)
);

-- What setup runs read on each host (SC-19 to SC-21), the latest per host,
-- kind and key: kind 'fips' (subject ''; state 'on' / 'off'), 'break_glass'
-- (subject the key's fingerprint; 'present' / 'absent'), 'retire' (subject a
-- retired key's fingerprint; 'gone' / 'present' / 'not_confirmed'), and
-- 'retired_key' (a retired key re-checked by a later run; 'absent' /
-- 'present_again').
CREATE TABLE scope_host_readings (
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

-- The static keys a Retire run removed from the scope's hosts (SC-19, SC-20):
-- every later setup run re-checks them. Cleared by a switch back to keys
-- ("Answers" row 21).
CREATE TABLE scope_retired_keys (
    scope_id          TEXT NOT NULL REFERENCES scopes(id) ON DELETE CASCADE,
    fingerprint       TEXT NOT NULL,
    public_key        TEXT NOT NULL,
    credential_id     TEXT,
    credential_label  TEXT,
    retired_by        TEXT NOT NULL,
    retired_at        TEXT NOT NULL,
    run_id            TEXT,
    PRIMARY KEY (scope_id, fingerprint)
);
