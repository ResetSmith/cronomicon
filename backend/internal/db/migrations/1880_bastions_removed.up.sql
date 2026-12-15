-- 2.6.0 DS1: bastions are removed (DS-9, the owner, 2026-12-03; question 280,
-- 2026-12-11). Cronomicon no longer hops through a jump host of its own: a
-- runner placed inside a network does what a bastion did. A jump an agency
-- writes into its own Ansible inventory is Ansible's, not a Cronomicon
-- bastion, and is untouched (and not advertised).
--
-- Nothing is refused (question 280): 2.5.8's notice bastion_in_use and
-- `cronomicon preflight` listed what still used one. A host record that named
-- a bastion (`via`) is dialled directly from now on, which fails as unreachable
-- where the hop was needed.
--
-- What stays, as history: secret_uses.via = 'bastion_auth' (a CHECK value;
-- removing it is a table rebuild, 1770's lesson, for nothing),
-- carried_server_host_keys.kind = 'bastion' (the 2.3.0 upgrade's record), and
-- change_log rows of the category "Bastions".

-- The agency delete guard names bastions. It is replaced BEFORE the table goes:
-- a trigger that names a dropped table fails every DELETE it fires on, and
-- makes SQLite's DROP COLUMN (below) refuse while it re-reads the schema.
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
  OR EXISTS (SELECT 1 FROM runners WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM jobs WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM workflows WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM schedules WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM calendars WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM git_repos WHERE agency_id = OLD.id)
  OR EXISTS (SELECT 1 FROM alert_config WHERE owner_agency = OLD.id)
  OR EXISTS (SELECT 1 FROM alert_targets WHERE owner_agency = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'agency_in_use: the agency still has scopes, runners, secrets, variables, keys, host records, definitions, calendars, a repository, alert rules or push targets');
END;

-- The table, with its index and its three triggers (1230, 1670).
DROP TABLE bastions;

-- A host record that named a bastion was last tested THROUGH it: that status
-- describes a connection it will not make again (settings/inventory.go resets
-- it the same way when a record's dial address moves). The review of DS1,
-- finding 3.
UPDATE ssh_hosts SET status = 'unverified', last_checked_at = NULL WHERE COALESCE(via, '') <> '';

-- A host record's bastion: `via` (040, the one that was read) and `bastion_id`
-- (004, read by nothing since 040). Neither is used by an index, a trigger or
-- a constraint, so DROP COLUMN takes them (1270's precedent on this table).
ALTER TABLE ssh_hosts DROP COLUMN via;
ALTER TABLE ssh_hosts DROP COLUMN bastion_id;

-- A certificate connection test's finding that a host was behind a bastion
-- (2.5.8's readiness state) no longer describes the host, which is now dialled
-- directly: it reads as not tested until a test says otherwise. The CHECK keeps
-- the value (a rebuild for nothing).
DELETE FROM scope_readiness WHERE state = 'behind_bastion';

-- The notices nothing will reconcile again: bastion_in_use (its check is gone)
-- is resolved; the other kinds that named a bastion by subject resolve on their
-- check's next pass, which no longer finds them.
UPDATE notices SET resolved_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
 WHERE kind = 'bastion_in_use' AND resolved_at IS NULL;
