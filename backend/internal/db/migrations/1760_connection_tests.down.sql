-- 1760_connection_tests, down. Lossy: connection tests and their uses go, and
-- every use loses its scope.
DROP TABLE runner_tests;
DELETE FROM secret_uses WHERE via = 'test';
CREATE TABLE secret_uses_old (
    id           INTEGER PRIMARY KEY,
    at           TEXT NOT NULL,
    trace_id     TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('secret', 'key')),
    row_id       TEXT NOT NULL,
    owner_agency TEXT NOT NULL,
    via          TEXT NOT NULL CHECK (via IN ('binding', 'become', 'override', 'connect_as', 'host_auth', 'bastion_auth')),
    ref_name     TEXT NOT NULL,
    job_uid      TEXT,
    job_name     TEXT,
    runner_id    TEXT,
    runner_name  TEXT,
    UNIQUE (trace_id, kind, row_id, via)
);
INSERT INTO secret_uses_old (id, at, trace_id, kind, row_id, owner_agency, via, ref_name, job_uid, job_name, runner_id, runner_name)
SELECT id, at, trace_id, kind, row_id, owner_agency, via, ref_name, job_uid, job_name, runner_id, runner_name FROM secret_uses;
DROP TABLE secret_uses;
ALTER TABLE secret_uses_old RENAME TO secret_uses;
CREATE INDEX secret_uses_row_at ON secret_uses (row_id, at);
CREATE INDEX secret_uses_owner_at ON secret_uses (owner_agency, at);
