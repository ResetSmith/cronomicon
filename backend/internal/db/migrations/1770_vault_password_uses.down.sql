-- 1770_vault_password_uses, down. Lossy: the Ansible Vault passwords' uses go.
DELETE FROM secret_uses WHERE via = 'vault_password';
CREATE TABLE secret_uses_old (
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
INSERT INTO secret_uses_old SELECT * FROM secret_uses;
DROP TABLE secret_uses;
ALTER TABLE secret_uses_old RENAME TO secret_uses;
CREATE INDEX secret_uses_row_at ON secret_uses (row_id, at);
CREATE INDEX secret_uses_owner_at ON secret_uses (owner_agency, at);
