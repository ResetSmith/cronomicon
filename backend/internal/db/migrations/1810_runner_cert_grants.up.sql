-- 1810_runner_cert_grants (2.5.8 SC3b: SC-9, SC-24, SC-25).
--
-- A grant says one runner may be certified for one login name (a principal)
-- on one scope of its agency, or on every scope of it (scope_id ''). A
-- certificate's principals are the grant's for the run's scope. NO foreign
-- key to runners, as runner_keys and scope_runners have none: the record
-- outlives its runner, and Restore placement carries it to the runner that
-- takes the placement (SC-9). None to scopes either: a scope a sync prunes
-- and makes again has a new id, and a grant on a scope that is gone grants
-- nothing. agency_id is the runner's owner when granted, which the scope's
-- agency must be (the same-agency rule, checked by the writer).
CREATE TABLE runner_cert_grants (
    runner_id   TEXT NOT NULL,
    scope_id    TEXT NOT NULL DEFAULT '',
    principal   TEXT NOT NULL,
    agency_id   TEXT NOT NULL CHECK (agency_id <> 'global'),
    runner_name TEXT NOT NULL DEFAULT '',
    granted_by  TEXT NOT NULL,
    granted_at  TEXT NOT NULL,
    PRIMARY KEY (runner_id, scope_id, principal)
);
CREATE INDEX runner_cert_grants_scope ON runner_cert_grants(scope_id);
CREATE INDEX runner_cert_grants_agency ON runner_cert_grants(agency_id);

-- SC-9: a change of a runner's owner drops its grants and stamps every
-- certificate of it that has not expired revoked, on every scope, in the
-- same statement (SC-15: as a deregister does). A trigger, as for runner_keys
-- (runners_owner_changed_drops_runner_keys): the owner changes by more than
-- one writer, and the rule must not depend on each remembering.
CREATE TRIGGER runners_owner_changed_drops_cert_grants
AFTER UPDATE OF owner_agency ON runners
WHEN OLD.owner_agency IS NOT NEW.owner_agency
BEGIN
    DELETE FROM runner_cert_grants WHERE runner_id = NEW.id;
    UPDATE ssh_cert_issuances
       SET revoked_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), revoked_by = 'system: the runner''s owner changed'
     WHERE runner_id = NEW.id AND revoked_at IS NULL
       AND valid_before > strftime('%Y-%m-%dT%H:%M:%SZ', 'now');
END;

-- SC-25: the addresses every certificate issued to the runner is held to
-- (source-address), a JSON list of addresses and CIDR blocks; empty is none.
ALTER TABLE runners ADD COLUMN cert_source_addresses TEXT NOT NULL DEFAULT '[]';

-- SC-24, SC-25: Restore placement carries the previous runner's "Allow keys
-- kept on this runner" ('true', 'false', or '' for no setting) and its
-- source addresses, so the snapshot keeps them. NULL is "not recorded" (a
-- snapshot from before 2.5.8): an accept then leaves the runner's own
-- values as they are.
ALTER TABLE runner_placement_history ADD COLUMN local_keys TEXT;
ALTER TABLE runner_placement_history ADD COLUMN cert_source_addresses TEXT;
