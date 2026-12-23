-- Nothing to undo: 'manual' was the defect, and 'webhook' is a value every
-- earlier release reads (migration 950's CHECK allows it). A parked row's
-- origin_kind 'token' is read by an earlier release as an ad-hoc deferral
-- (any kind but 'reaction'), so it promotes as 'manual', as it did. Which
-- rows were rewritten is not recorded.
SELECT 1;
