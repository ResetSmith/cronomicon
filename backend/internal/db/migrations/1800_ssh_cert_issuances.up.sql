-- 1800_ssh_cert_issuances (2.5.8 SC3: SC-11).
--
-- The issuance ledger: one row per SSH certificate an agency's issuer signed,
-- written by settings.IssueSSHCertificate (the one signing path) after the
-- certificate passed SC-6's check, and before it is handed to anyone. It
-- records what was SIGNED, read from the certificate, not what was asked.
-- No foreign keys: the record outlives its run, runner, job and scope (the
-- names are kept beside the ids), as secret_uses does.
--
-- serial is the certificate's serial as sshd logs it: decimal, unsigned
-- 64-bit, kept as TEXT (SQLite's INTEGER is signed). store_serial is a store
-- issuer's hexadecimal as the store's own records show it (SC-6). principals,
-- extensions and source_addresses are JSON lists. purpose is run, renewal or
-- test; test_id names the connection test (SC-14). revoked_at / revoked_by
-- are stamped by a grant's removal, a deregister, the reaper and a runner's
-- change of owner (SC-15, SC-9).
--
-- Pruned by the fourteenth retention knob (certIssuances), and never while
-- the certificate is unexpired.
CREATE TABLE ssh_cert_issuances (
    id               TEXT PRIMARY KEY,
    at               TEXT NOT NULL,
    agency_id        TEXT NOT NULL,
    issuer           TEXT NOT NULL,
    slot             TEXT NOT NULL,
    ca_fingerprint   TEXT NOT NULL,
    serial           TEXT NOT NULL,
    store_serial     TEXT,
    key_id           TEXT NOT NULL,
    public_key       TEXT NOT NULL,
    principals       TEXT NOT NULL,
    extensions       TEXT NOT NULL DEFAULT '[]',
    source_addresses TEXT NOT NULL DEFAULT '[]',
    valid_after      TEXT NOT NULL,
    valid_before     TEXT NOT NULL,
    purpose          TEXT NOT NULL CHECK (purpose IN ('run', 'renewal', 'test')),
    trace_id         TEXT,
    runner_id        TEXT,
    runner_name      TEXT,
    job_uid          TEXT,
    job_name         TEXT,
    scope_id         TEXT,
    scope_name       TEXT,
    test_id          TEXT,
    revoked_at       TEXT,
    revoked_by       TEXT
);
CREATE INDEX ssh_cert_issuances_agency_at ON ssh_cert_issuances(agency_id, at);
CREATE INDEX ssh_cert_issuances_serial ON ssh_cert_issuances(serial);
CREATE INDEX ssh_cert_issuances_runner ON ssh_cert_issuances(runner_id, valid_before);
CREATE INDEX ssh_cert_issuances_trace ON ssh_cert_issuances(trace_id);
