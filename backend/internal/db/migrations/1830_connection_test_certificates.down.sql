-- 1830_connection_test_certificates, down. Lossy: certificate tests and their
-- per-host results go (their ledger rows, purpose 'test', stay).
DROP TABLE runner_test_hosts;
CREATE TABLE runner_tests_old (
    id               TEXT PRIMARY KEY,
    runner_id        TEXT NOT NULL,
    runner_name      TEXT NOT NULL,
    owner_agency     TEXT NOT NULL,
    credential_id    TEXT NOT NULL,
    credential_label TEXT NOT NULL,
    scope            TEXT,
    host             TEXT NOT NULL,
    login_user       TEXT,
    actor_relation   TEXT,
    status           TEXT NOT NULL CHECK (status IN ('queued', 'delivered', 'handed', 'refused',
                         'connected', 'host_key_untrusted', 'auth_refused', 'unreachable', 'timed_out')),
    detail           TEXT,
    requested_by     TEXT NOT NULL,
    requested_at     TEXT NOT NULL,
    delivered_at     TEXT,
    handed_at        TEXT,
    finished_at      TEXT
);
INSERT INTO runner_tests_old (id, runner_id, runner_name, owner_agency, credential_id, credential_label, scope, host,
                              login_user, actor_relation, status, detail, requested_by, requested_at, delivered_at,
                              handed_at, finished_at)
SELECT id, runner_id, runner_name, owner_agency, credential_id, credential_label, scope, host,
       login_user, actor_relation, status, detail, requested_by, requested_at, delivered_at, handed_at, finished_at
  FROM runner_tests WHERE auth = 'key';
DROP TABLE runner_tests;
ALTER TABLE runner_tests_old RENAME TO runner_tests;
CREATE INDEX runner_tests_runner_at ON runner_tests (runner_id, requested_at);
CREATE INDEX runner_tests_credential_at ON runner_tests (credential_id, requested_at);
CREATE INDEX runner_tests_queued ON runner_tests (runner_id) WHERE status = 'queued';
