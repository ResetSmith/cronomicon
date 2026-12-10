-- 1760_connection_tests (2.5.7 RK4: RK-8, RK-19).
--
-- secret_uses is rebuilt (the 170/490 method: it has no triggers and no foreign
-- keys in or out, and two indexes) to widen via with 'test', a connection test's
-- use of a key, and to add scope: the run's scope when the row was written (a
-- connection test's scope, if it named one), because the table names no host or
-- scope and outlives the run it names. NULL on rows from before 2.5.7.
CREATE TABLE secret_uses_new (
    id           INTEGER PRIMARY KEY,
    at           TEXT NOT NULL,
    trace_id     TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('secret', 'key')),
    row_id       TEXT NOT NULL,
    owner_agency TEXT NOT NULL,
    via          TEXT NOT NULL CHECK (via IN ('binding', 'become', 'override', 'connect_as', 'host_auth', 'bastion_auth', 'test')),
    ref_name     TEXT NOT NULL,
    job_uid      TEXT,
    job_name     TEXT,
    runner_id    TEXT,
    runner_name  TEXT,
    scope        TEXT,
    UNIQUE (trace_id, kind, row_id, via)
);
INSERT INTO secret_uses_new (id, at, trace_id, kind, row_id, owner_agency, via, ref_name, job_uid, job_name, runner_id, runner_name)
SELECT id, at, trace_id, kind, row_id, owner_agency, via, ref_name, job_uid, job_name, runner_id, runner_name FROM secret_uses;
DROP TABLE secret_uses;
ALTER TABLE secret_uses_new RENAME TO secret_uses;
CREATE INDEX secret_uses_row_at ON secret_uses (row_id, at);
CREATE INDEX secret_uses_owner_at ON secret_uses (owner_agency, at);

-- runner_tests: an agent's login attempt to one host with one key (RK-8). The
-- request names the runner, the key and the host; the poll hands the agent the
-- test's id (status delivered), the agent fetches the material once (handed),
-- and its answer closes the row. A test is timed out when no poll picks it up
-- within two minutes, or it is not answered within 60 seconds of the poll that
-- did (written so by the next request or read that meets it). No foreign keys: the record outlives
-- the runner, the key and the host record (the ledger's and secret_uses' rule).
CREATE TABLE runner_tests (
    id               TEXT PRIMARY KEY,
    runner_id        TEXT NOT NULL,
    runner_name      TEXT NOT NULL,
    owner_agency     TEXT NOT NULL,
    credential_id    TEXT NOT NULL,
    credential_label TEXT NOT NULL,
    scope            TEXT,
    host             TEXT NOT NULL,
    login_user       TEXT,
    -- How the person who asked stands to the key's agency (2.5.1 SG-11), judged
    -- when they ask and written on the change-log row of the handover.
    actor_relation   TEXT,
    -- refused: the server would not hand the material over when the agent
    -- asked (the key was no longer assigned, or delivery was switched off).
    status           TEXT NOT NULL CHECK (status IN ('queued', 'delivered', 'handed', 'refused',
                         'connected', 'host_key_untrusted', 'auth_refused', 'unreachable', 'timed_out')),
    detail           TEXT,
    requested_by     TEXT NOT NULL,
    requested_at     TEXT NOT NULL,
    delivered_at     TEXT,
    handed_at        TEXT,
    finished_at      TEXT
);
CREATE INDEX runner_tests_runner_at ON runner_tests (runner_id, requested_at);
CREATE INDEX runner_tests_credential_at ON runner_tests (credential_id, requested_at);
-- The poll's probe ("is a test waiting for this runner?") on an idle runner.
CREATE INDEX runner_tests_queued ON runner_tests (runner_id) WHERE status = 'queued';
