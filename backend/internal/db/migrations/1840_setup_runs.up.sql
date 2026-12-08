-- 1840_setup_runs (2.5.8 SC5b: SC-19).
--
-- A setup run (Prepare hosts, Prepare new hosts, Retire the static key,
-- replacing the break-glass key, publishing a next CA) belongs to a scope, not
-- to a job: written with no definition (NoDefinition) and a job_name no job can
-- hold, and told by setup_action IS NOT NULL, never by a name or a uid. Every
-- place that falls back from job_uid to (source, name) reads setup_action
-- first. trigger_kind stays 'manual' (a new value would be a runs rebuild);
-- the setup origin is the gate matrix's, in Go.
--
-- become_secret is the become password a setup run names (question 258): a
-- job's is named on the job, and a setup run has none, so it is frozen on the
-- run. The three places that read a job's (the claim's runHasBecomeSQL and its
-- mirrors, the manifest's becomeSecretFor, the run writer's become-file
-- requirement) read the run's for a setup run.
ALTER TABLE runs ADD COLUMN setup_action TEXT
    CHECK (setup_action IS NULL OR setup_action IN ('prepare', 'prepare_new', 'retire', 'break_glass', 'publish_next'));
ALTER TABLE runs ADD COLUMN become_secret TEXT;

-- One setup run at a time per scope (SC-19, 409 setup_run_busy): the writer
-- asks, and the partial index keeps the ask a seek.
CREATE INDEX runs_setup_active ON runs(scope, setup_action) WHERE setup_action IS NOT NULL AND status IN ('queued', 'running');
