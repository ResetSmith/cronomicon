-- 2.6.0 DS4 (questions 277 and 281): Cronomicon no longer publishes to a
-- repository, so the permission that gated it goes: roles.publish_schedule
-- ("publishSchedule"; migration 800). It gated POST /schedules/publish and
-- nothing else that did work.
--
-- The built-in role `approver` differed from `operator` ONLY by that
-- permission (800: approver = trigger, kill, publish; operator = trigger,
-- kill). What becomes of it (question 281, the owner's answer (a)), judged
-- against `operator` AS IT IS NOW, not as it shipped, on every permission
-- that stays:
--
--   same, and nothing names it: removed.
--   same, and grants or service accounts name it: they are moved to
--     `operator`, which is the same access, and it is removed. A group that
--     already holds `operator` on the same agency (or on every agency) keeps
--     that one grant; the `approver` one beside it is deleted, since
--     idx_access_grants_dedupe allows one.
--   not the same (an administrator edited one of the two, or `operator` is
--     gone): kept, as an ordinary role (builtin = 0, so it can be deleted),
--     its description no longer saying it publishes when it is still the
--     shipped one. Whoever holds it keeps exactly what it grants.
--
-- Nobody's access changes in any of the three. `cronomicon preflight` says
-- which applies and names the grants (preflight/v260.go; a test holds the two
-- to one outcome).

CREATE TEMP TABLE _approver_260 AS
SELECT EXISTS (
    SELECT 1 FROM roles a JOIN roles o ON o.name = 'operator'
     WHERE a.name = 'approver'
       AND a.trigger_jobs = o.trigger_jobs AND a.kill_jobs = o.kill_jobs
       AND a.manage_env_vars = o.manage_env_vars AND a.configure_app = o.configure_app
       AND a.manage_roles = o.manage_roles AND a.compose = o.compose
       AND a.manage_freezes = o.manage_freezes
) AS same;

-- A role is matched as login matches it (auth.CanonRole: Go's TrimSpace and
-- ToLower). SQL's trim() takes off spaces alone, so the white space TrimSpace
-- knows is named: a hand-written grant on "approver<TAB>" resolved to the role
-- at login, and would have been left naming a role that is gone.
UPDATE OR IGNORE access_grants SET role = 'operator'
 WHERE lower(trim(role, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288))) = 'approver' AND (SELECT same FROM _approver_260) = 1;
-- What the dedupe index held back: the group holds `operator` there already.
DELETE FROM access_grants
 WHERE lower(trim(role, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288))) = 'approver' AND (SELECT same FROM _approver_260) = 1;
UPDATE service_accounts SET role = 'operator'
 WHERE lower(trim(role, char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288))) = 'approver' AND (SELECT same FROM _approver_260) = 1;
DELETE FROM roles
 WHERE name = 'approver' AND (SELECT same FROM _approver_260) = 1;

UPDATE roles SET builtin = 0,
       description = CASE WHEN description = 'Runs jobs and publishes definitions to GitLab.'
                          THEN 'Runs and stops jobs. (Until 2.6.0 it also published definitions to a repository.)'
                          ELSE description END
 WHERE name = 'approver';

DROP TABLE _approver_260;

ALTER TABLE roles DROP COLUMN publish_schedule;
