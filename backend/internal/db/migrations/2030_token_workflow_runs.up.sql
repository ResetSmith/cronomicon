-- 2.7.2 (item 18, UN-Q16): a workflow a service account started was recorded
-- as trigger_kind 'manual' (the token routes called the session handler, which
-- passed no kind, and a deferred start was promoted as 'manual'), while the
-- same account's job runs and its refused workflow starts were 'webhook'. The
-- code records 'webhook' from 2.7.2; this puts the past rows right, and marks
-- a token's deferred start still waiting so its promotion records it so.
--
-- A service account's runs carry triggered_by = 'svc:' || its name
-- (auth.ServiceActor; a name may not contain ':'). The match is the PREFIX,
-- not the name of an account the installation still holds: a revoked
-- account is deleted with its agency (service_accounts.agency_id ON DELETE
-- CASCADE; only an unrevoked one keeps its agency from being deleted), so its
-- runs would be missed. The cost is the other way: nothing refuses a
-- person's sign-in that begins with 'svc:', and such a person's workflow runs
-- would be relabelled too (UPGRADING.md says so). Only the label moves.
UPDATE workflow_runs
   SET trigger_kind = 'webhook'
 WHERE trigger_kind = 'manual'
   AND triggered_by LIKE 'svc:%';

-- A workflow a token deferred before 2.7.2 is parked with no origin_kind and
-- would be promoted as 'manual'; scheduler.OriginKindToken makes it 'webhook'.
-- (A job needs nothing: its frozen params carry the kind.)
UPDATE pending_runs
   SET origin_kind = 'token'
 WHERE kind = 'workflow'
   AND origin_kind IS NULL
   AND scheduled_by LIKE 'svc:%';
