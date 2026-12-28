-- 2.7.3: a workflow run says which step each of its runs was for, and which
-- step stopped it.
--
-- step_node_id is the id of the step in the workflow run's steps_snapshot. The
-- first attempt's run HAS that id; each retry is a run of its own with a fresh
-- one, and nothing said which step it retried, so the step graph showed the
-- first attempt for good. NULL for a run that is no workflow's step, and for a
-- run from before 2.7.3, which reads as its own id (the first attempt's).
-- workflow_runs.parent_node_id (950) is the same thing for a sub-workflow.
ALTER TABLE runs ADD COLUMN step_node_id TEXT;

-- halted_by_run is the run (or the sub-workflow's workflow run) at which the
-- walk stopped. It is apart from queued_reason on purpose: a stored reason is
-- what raises the workflow's own alert and its row on the Dashboard
-- (workflow.StoppedSQL), and a step a person stopped raises neither. No foreign
-- key: the run may be cleaned up before the workflow's.
ALTER TABLE workflow_runs ADD COLUMN halted_by_run TEXT;
