-- 1770_vault_password_uses (2.5.7 RK5: RK-20).
--
-- secret_uses.via gains 'vault_password': the Ansible Vault password a job
-- names, delivered as a secret file. RK-20 meant it for 1760's rebuild, which
-- did not carry it; an INSERT OR IGNORE of a value its CHECK refuses drops the
-- row without a word, so it is a rebuild of its own (the 170/490 method again:
-- no triggers, no foreign keys, its two indexes re-made).
CREATE TABLE secret_uses_new (
    id           INTEGER PRIMARY KEY,
    at           TEXT NOT NULL,
    trace_id     TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('secret', 'key')),
    row_id       TEXT NOT NULL,
    owner_agency TEXT NOT NULL,
    via          TEXT NOT NULL CHECK (via IN ('binding', 'become', 'override', 'connect_as', 'host_auth', 'bastion_auth', 'test', 'vault_password')),
    ref_name     TEXT NOT NULL,
    job_uid      TEXT,
    job_name     TEXT,
    runner_id    TEXT,
    runner_name  TEXT,
    scope        TEXT,
    UNIQUE (trace_id, kind, row_id, via)
);
INSERT INTO secret_uses_new SELECT id, at, trace_id, kind, row_id, owner_agency, via, ref_name, job_uid, job_name, runner_id, runner_name, scope FROM secret_uses;
DROP TABLE secret_uses;
ALTER TABLE secret_uses_new RENAME TO secret_uses;
CREATE INDEX secret_uses_row_at ON secret_uses (row_id, at);
CREATE INDEX secret_uses_owner_at ON secret_uses (owner_agency, at);
