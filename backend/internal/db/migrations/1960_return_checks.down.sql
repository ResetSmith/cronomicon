-- Lossy: what each definition kept in the app had to check is dropped.
DROP TRIGGER IF EXISTS definition_return_checks_job_gone;
DROP TRIGGER IF EXISTS definition_return_checks_workflow_gone;
DROP TRIGGER IF EXISTS definition_return_checks_schedule_gone;
DROP TABLE IF EXISTS definition_return_checks;
