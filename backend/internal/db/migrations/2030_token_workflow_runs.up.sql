-- 2.7.2 (item 18, UN-Q16): a workflow a service account started was recorded
-- as trigger_kind 'manual' (the token routes called the session handler, which
-- passed no kind, and a deferred start was promoted as 'manual'), while the
-- same account's job runs and its refused workflow starts were 'webhook'. The
-- code records 'webhook' from 2.7.2; this puts the past rows right.
--
-- A service account's runs carry triggered_by = 'svc:' || its name
-- (auth.ServiceActor; a name may not contain ':'). The match is to an account
-- the installation holds, not the prefix alone, since nothing refuses a
-- person's sign-in that begins with 'svc:'. An account's row is never deleted
-- (a revoke stamps revoked_at; an agency that holds one cannot be deleted),
-- so every account that ever started a run is still there to match.
UPDATE workflow_runs
   SET trigger_kind = 'webhook'
 WHERE trigger_kind = 'manual'
   AND triggered_by LIKE 'svc:%'
   AND EXISTS (SELECT 1 FROM service_accounts sa WHERE 'svc:' || sa.name = workflow_runs.triggered_by);
