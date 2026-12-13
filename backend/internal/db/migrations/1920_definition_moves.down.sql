-- Lossy: the marks go. A definition that was marked is left as it is, owned
-- by whoever owned it; nothing that was moved is moved back.
DROP TRIGGER IF EXISTS definition_moves_schedule_moved;
DROP TRIGGER IF EXISTS definition_moves_schedule_binned;
DROP TRIGGER IF EXISTS definition_moves_workflow_moved;
DROP TRIGGER IF EXISTS definition_moves_workflow_binned;
DROP TRIGGER IF EXISTS definition_moves_job_moved;
DROP TRIGGER IF EXISTS definition_moves_job_binned;
DROP TRIGGER IF EXISTS definition_moves_schedule_gone;
DROP TRIGGER IF EXISTS definition_moves_workflow_gone;
DROP TRIGGER IF EXISTS definition_moves_job_gone;
DROP TABLE IF EXISTS definition_moves;
