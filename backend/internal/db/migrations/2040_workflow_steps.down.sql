-- Lossy: which step a retry was for, and which step stopped a workflow, are
-- recorded nowhere else.
ALTER TABLE workflow_runs DROP COLUMN halted_by_run;
ALTER TABLE runs DROP COLUMN step_node_id;
