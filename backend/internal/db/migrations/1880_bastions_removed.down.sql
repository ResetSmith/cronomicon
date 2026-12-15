-- Reverse 1880. LOSSY: the bastion records, each host record's `via` and the
-- behind-a-bastion readiness rows are gone and do not come back. The table and
-- the columns are put back empty, with the index and triggers they had at
-- 1870, so the release this rolls back to finds the schema it reads.

CREATE TABLE bastions (
    id               TEXT PRIMARY KEY,
    hostname         TEXT NOT NULL,
    port             INTEGER NOT NULL DEFAULT 22,
    username         TEXT,
    created_by       TEXT,
    created_at       TEXT NOT NULL,
    last_modified_by TEXT,
    last_modified_at TEXT,
    name             TEXT NOT NULL DEFAULT '',
    address          TEXT NOT NULL DEFAULT '',
    zone             TEXT,
    auth_key_env_var TEXT,
    status           TEXT NOT NULL DEFAULT 'unverified',
    last_checked_at  TEXT,
    auth_credential_id TEXT REFERENCES ssh_credentials(id),
    owner_agency     TEXT NOT NULL DEFAULT 'global'
);
CREATE INDEX idx_bastions_owner ON bastions (owner_agency);
CREATE TRIGGER bastions_owner_required_insert BEFORE INSERT ON bastions WHEN NEW.owner_agency = ''
BEGIN
    SELECT RAISE(ABORT, 'owner_required: a bastion is owned by an agency, Global at the least');
END;
CREATE TRIGGER bastions_owner_required BEFORE UPDATE OF owner_agency ON bastions WHEN NEW.owner_agency = ''
BEGIN
    SELECT RAISE(ABORT, 'owner_required: a bastion is owned by an agency, Global at the least');
END;
CREATE TRIGGER bastions_not_made_central BEFORE UPDATE OF owner_agency ON bastions
WHEN NEW.owner_agency = 'global' AND COALESCE(OLD.owner_agency, '') NOT IN ('', 'global')
BEGIN
    SELECT RAISE(ABORT, 'central_runs_nothing: a bastion is not moved into the built-in administration agency');
END;

ALTER TABLE ssh_hosts ADD COLUMN bastion_id TEXT;
ALTER TABLE ssh_hosts ADD COLUMN via TEXT;

DROP TRIGGER agencies_no_delete_in_use;
CREATE TRIGGER agencies_no_delete_in_use BEFORE DELETE ON agencies
WHEN EXISTS (SELECT 1 FROM scope_agencies WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM runner_agencies WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM secret_agencies WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM env_var_agencies WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM ssh_credential_agencies WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM secrets WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM env_vars WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM ssh_credentials WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM ssh_hosts WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM bastions WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM runners WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM jobs WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM workflows WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM schedules WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM calendars WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM git_repos WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM alert_config WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM alert_targets WHERE owner_agency = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'agency_in_use: the agency still has scopes, runners, secrets, variables, keys, host records, bastions, definitions, calendars, a repository, alert rules or push targets');
END;
