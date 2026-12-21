-- Nothing to undo: 'manual' was the defect, and 'webhook' is a value every
-- earlier release reads (migration 950's CHECK allows it). Which rows were
-- rewritten is not recorded.
SELECT 1;
