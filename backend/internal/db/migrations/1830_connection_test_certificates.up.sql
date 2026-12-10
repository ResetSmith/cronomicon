-- 1830_connection_test_certificates (2.5.8 SC3f: SC-14).
--
-- A connection test may log in with a certificate: the test's runner makes a
-- per-run key, the agency's issuer in the test's slot signs it for the
-- runner's granted logins, and the agent tries every host of the scope in one
-- handover (one test in flight per runner, so a scope of 200 hosts is one test,
-- not 200). runner_tests is rebuilt once for it (1760 made the key columns and
-- the host NOT NULL):
--
--   auth             'key' (RK-8, as before) or 'certificate'
--   credential_*     the key's; NULL on a certificate test
--   host             the one host of a key test; NULL on a certificate test
--   issuer_slot      'active' or 'next' on a certificate test (SC-16's test of
--                    the next CA names 'next'), and the CA's fingerprint as the
--                    slot recorded it when the test was asked
--   login_names      a certificate test's logins (JSON list), narrowed to the
--                    runner's grants when asked, again at the handover and again
--                    at the signature
--   hosts_json       the hosts handed to the agent (JSON list of names): an
--                    answer may name no other
--   answer_window_seconds  how long the test may take from the poll that told
--                    the agent: 60 for a key test, more for a batch
--   cert_issued_at   the one certificate a test is signed (SC-11's row has
--                    purpose 'test' and the test's id)
--   status           'failed' is a certificate test's whole-batch answer when
--                    any host or login did not connect (the per-host rows say
--                    which); its single-host statuses stay a key test's
--
-- runner_test_hosts holds a certificate test's per-host, per-login results,
-- with the runner that tested (SC-25's addresses differ per runner). It cascades
-- from its test: a later rebuild of runner_tests must stash and restore it, as
-- 890 does run_agencies. Retention prunes the parent (secretUses' window).
CREATE TABLE runner_tests_new (
    id               TEXT PRIMARY KEY,
    runner_id        TEXT NOT NULL,
    runner_name      TEXT NOT NULL,
    owner_agency     TEXT NOT NULL,
    auth             TEXT NOT NULL DEFAULT 'key' CHECK (auth IN ('key', 'certificate')),
    credential_id    TEXT,
    credential_label TEXT,
    scope            TEXT,
    host             TEXT,
    login_user       TEXT,
    issuer_slot      TEXT CHECK (issuer_slot IN ('active', 'next')),
    ca_fingerprint   TEXT,
    login_names      TEXT,
    hosts_json       TEXT,
    answer_window_seconds INTEGER NOT NULL DEFAULT 60 CHECK (answer_window_seconds > 0),
    cert_issued_at   TEXT,
    actor_relation   TEXT,
    status           TEXT NOT NULL CHECK (status IN ('queued', 'delivered', 'handed', 'refused',
                         'connected', 'host_key_untrusted', 'auth_refused', 'unreachable', 'timed_out', 'failed')),
    detail           TEXT,
    requested_by     TEXT NOT NULL,
    requested_at     TEXT NOT NULL,
    delivered_at     TEXT,
    handed_at        TEXT,
    finished_at      TEXT,
    -- 'failed' is a certificate test's batch answer only (the review of SC3f,
    -- M4: a key row with it would refuse the down migration).
    CHECK (status <> 'failed' OR auth = 'certificate'),
    -- One kind or the other, never a mix.
    CHECK ((auth = 'key' AND credential_id IS NOT NULL AND credential_label IS NOT NULL AND host IS NOT NULL
                AND issuer_slot IS NULL AND ca_fingerprint IS NULL AND login_names IS NULL AND cert_issued_at IS NULL)
        OR (auth = 'certificate' AND credential_id IS NULL AND credential_label IS NULL AND host IS NULL
                AND issuer_slot IS NOT NULL AND ca_fingerprint IS NOT NULL AND login_names IS NOT NULL
                AND scope IS NOT NULL AND login_user IS NULL))
);
INSERT INTO runner_tests_new (id, runner_id, runner_name, owner_agency, auth, credential_id, credential_label, scope, host,
                              login_user, actor_relation, status, detail, requested_by, requested_at, delivered_at,
                              handed_at, finished_at)
SELECT id, runner_id, runner_name, owner_agency, 'key', credential_id, credential_label, scope, host,
       login_user, actor_relation, status, detail, requested_by, requested_at, delivered_at, handed_at, finished_at
  FROM runner_tests;
DROP TABLE runner_tests;
ALTER TABLE runner_tests_new RENAME TO runner_tests;
CREATE INDEX runner_tests_runner_at ON runner_tests (runner_id, requested_at);
CREATE INDEX runner_tests_credential_at ON runner_tests (credential_id, requested_at);
CREATE INDEX runner_tests_queued ON runner_tests (runner_id) WHERE status = 'queued';

CREATE TABLE runner_test_hosts (
    test_id    TEXT NOT NULL REFERENCES runner_tests (id) ON DELETE CASCADE,
    host       TEXT NOT NULL,
    login      TEXT NOT NULL,
    runner_id  TEXT NOT NULL,
    -- refused: the server did not hand the host over (behind a bastion, or
    -- it does not resolve); the others are the agent's answers.
    result     TEXT NOT NULL CHECK (result IN ('connected', 'host_key_untrusted', 'auth_refused', 'unreachable',
                                                'timed_out', 'refused')),
    detail     TEXT,
    at         TEXT NOT NULL,
    PRIMARY KEY (test_id, host, login)
);
