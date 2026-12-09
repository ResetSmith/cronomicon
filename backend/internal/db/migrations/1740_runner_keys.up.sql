-- 1740_runner_keys (2.5.7 RK1: RK-1, RK-2, RK-3).
--
-- Keys by runner. An assignment says one runner may be handed one key; a
-- RESTRICTED key reaches its assigned runners only, an unrestricted one any
-- runner of its agency, as every key did before 2.5.7.
--
-- runner_keys has NO foreign key to runners, on purpose (RK-1): the record
-- outlives its runner, as scope_runners, the host-key ledger and secret_uses
-- do. A reaped or re-enrolled runner's rows keep the key closed to everyone
-- else; runner_name is the name when granted, for a runner that has gone. It
-- does reference ssh_credentials ON DELETE CASCADE: a deleted key has nothing
-- left to assign. A future rebuild of ssh_credentials must therefore stash and
-- restore runner_keys, as 890 does run_agencies
-- (db.TestRunnerKeysSurviveAnSSHCredentialsRebuild).
CREATE TABLE runner_keys (
  credential_id TEXT NOT NULL REFERENCES ssh_credentials(id) ON DELETE CASCADE,
  runner_id     TEXT NOT NULL,
  runner_name   TEXT NOT NULL DEFAULT '',
  granted_by    TEXT NOT NULL DEFAULT '',
  granted_at    TEXT NOT NULL,
  PRIMARY KEY (credential_id, runner_id)
);
CREATE INDEX idx_runner_keys_runner ON runner_keys(runner_id);

-- Restriction is a column, not the presence of rows (RK-2): removing the last
-- assignment must leave a key closed, not reopen it to the whole agency. It
-- never goes back to 0 (question 231). Every existing key stays 0; a key
-- created from 2.5.7 on is written 1 (sshkeys.Create, question 234).
ALTER TABLE ssh_credentials ADD COLUMN runner_restricted INTEGER NOT NULL DEFAULT 0
  CHECK (runner_restricted IN (0, 1));

-- An assignment is the key's OWNER agency's runner (RK-3). A key moved to
-- another agency, or a runner whose owner changes, loses its assignments in
-- the same statement; the key stays restricted. Triggers rather than writers:
-- moveOwner, the local runner's assignment and placement each change an owner,
-- and the invariant must not depend on every one of them remembering.
CREATE TRIGGER ssh_credentials_moved_drops_runner_keys
AFTER UPDATE OF owner_agency ON ssh_credentials
WHEN OLD.owner_agency IS NOT NEW.owner_agency
BEGIN
  DELETE FROM runner_keys WHERE credential_id = NEW.id;
END;

CREATE TRIGGER runners_owner_changed_drops_runner_keys
AFTER UPDATE OF owner_agency ON runners
WHEN OLD.owner_agency IS NOT NEW.owner_agency
BEGIN
  DELETE FROM runner_keys WHERE runner_id = NEW.id;
END;
